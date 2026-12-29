package games_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
	"github.com/LedLimon/quizzy/backend/internal/testutil/catalogweek"
)

func batch(ids ...string) games.Command {
	drafts := make([]string, len(ids))
	for i, id := range ids {
		drafts[i] = fmt.Sprintf(`{"gameId":%q,"expectedVersion":1}`, id)
	}
	return command(`{"drafts":[` + strings.Join(drafts, ",") + `]}`)
}

func confirm(p games.Preview, ids ...string) games.Command {
	body := string(batch(ids...).Body)
	return command(body[:len(body)-1] + `,"expectedPreviewVersion":"` + p.PreviewVersion + `"}`)
}

func preview(t *testing.T, s gameFixture, ids ...string) games.Preview {
	t.Helper()
	p, err := s.Preview(t.Context(), testutil.North, s.dima, batch(ids...))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func publish(t *testing.T, s gameFixture, cmd games.Command) games.Publication {
	t.Helper()
	pub, err := s.Publish(t.Context(), testutil.North, s.dima, cmd)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

func execGameSQL(t *testing.T, s gameFixture, sql string, args ...any) {
	t.Helper()
	if _, err := s.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func checkPublication(t *testing.T, s gameFixture, published, jobs, revision int) {
	t.Helper()
	var gotGames, gotAudit, gotJobs, gotRevision int
	err := s.Pool.QueryRow(t.Context(), `
		SELECT (SELECT count(*) FROM game WHERE status = 'PUBLISHED'),
			(SELECT count(*) FROM audit_log WHERE action = 'GAME_PUBLISHED'),
			(SELECT count(*) FROM delivery_job WHERE kind = 'REFRESH_PIN'),
			schedule_revision FROM team WHERE id = $1`, testutil.North).Scan(&gotGames, &gotAudit, &gotJobs, &gotRevision)
	if err != nil || gotGames != published || gotAudit != published || gotJobs != jobs || gotRevision != revision {
		t.Fatalf("published=%d audit=%d jobs=%d revision=%d: %v", gotGames, gotAudit, gotJobs, gotRevision, err)
	}
}

func TestPreviewEdition(t *testing.T) {
	s := setupGames(t)
	var ids []string
	for _, tc := range []struct{ title, number string }{
		{"Квиз №10", "1"},
		{"Другая #   5", "№5"},
	} {
		body := strings.Replace(draftBody, `"title":"Кино"`, fmt.Sprintf(`"title":%q,"number":%q`, tc.title, tc.number), 1)
		ids = append(ids, createGame(t, s, command(body)).Game.ID)
	}
	p := preview(t, s, ids...)
	if !strings.Contains(p.PinText, "Квиз №10 №1\n") || !strings.Contains(p.PinText, "Другая # 5\n") {
		t.Fatalf("incorrect edition suffix: %s", p.PinText)
	}
}

func TestPublishWeek(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	first := createGame(t, s, command(draftBody)).Game
	single := preview(t, s, first.ID)
	if single.TeamID != testutil.North || single.TeamName != "Север" || single.PreviewVersion == "" || len(single.Games) != 1 ||
		single.Games[0].Status != "DRAFT" || !strings.Contains(single.PinText, "Кино\n📅 Пт, 1 января 2027 · 00:30") ||
		strings.Contains(single.PinText, *first.Note) || single.Warnings == nil {
		t.Fatalf("unexpected preview: %+v", single)
	}
	checkPublication(t, s, 0, 0, 0)
	one := publish(t, s, confirm(single, first.ID))
	if !slices.Equal(one.GameIDs, []string{first.ID}) || one.Pin.Status != "PENDING" || !one.Pin.CanPin || one.Pin.ScheduleRevision != 1 {
		t.Fatalf("publication: %+v", one)
	}
	execGameSQL(t, s, `WITH sent AS (
		UPDATE delivery_job SET status='SENT', attempts=1, message_id=53, updated_at=$2
		WHERE team_id=$1 AND game_id IS NULL AND kind='REFRESH_PIN'
		AND payload='{"revision":1,"reason":"publish"}'::jsonb RETURNING id, team_id)
		INSERT INTO delivery_attempt(job_id, attempt, chat_id)
		SELECT s.id, 1, t.chat_id FROM sent s JOIN team t ON t.id=s.team_id`, testutil.North, now)
	ids := []string{}
	for i := range 3 {
		body := strings.Replace(draftBody, "Кино", fmt.Sprintf("Лига %d", i), 1)
		body = strings.Replace(body, "01-01", fmt.Sprintf("01-0%d", i+1), 1)
		ids = append(ids, createGame(t, s, command(body)).Game.ID)
	}
	other := createGame(t, s, command(strings.Replace(draftBody, "Кино", "Не выбрана", 1))).Game
	p := preview(t, s, ids...)
	if p.Scope != "SELECTED_DRAFTS" || len(p.Games) != 3 || len(p.Warnings) != 0 || strings.Contains(p.PinText, "Кино") ||
		strings.Count(p.PinText, "Лига") != 3 || strings.Contains(p.PinText, "Не выбрана") {
		t.Fatalf("preview must include only selected drafts: %s", p.PinText)
	}
	if _, err := s.Publish(ctx, testutil.North, s.dima, confirm(p, ids[0])); !errors.Is(err, games.ErrVersion) {
		t.Fatalf("subset: %v", err)
	}
	slices.Reverse(ids)
	cmd := confirm(p, ids...)
	pub := publish(t, s, cmd)
	if pub.TeamID != testutil.North || len(pub.GameIDs) != 3 || pub.Pin.ScheduleRevision != 2 || !reflect.DeepEqual(pub, publish(t, s, cmd)) {
		t.Fatalf("batch or replay: %+v", pub)
	}
	if pub.ID == "" || pub.ID == one.ID || pub.Delivery == nil || pub.Delivery.Status != "PENDING" ||
		pub.Pin.RenderedRevision != nil || pub.Pin.LastSuccessAt != nil || pub.Delivery.MessageID != nil {
		t.Fatalf("delivery belongs to another publication: %+v", pub)
	}
	if _, err := s.Publish(ctx, testutil.North, s.julia, cmd); !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("player: %v", err)
	}
	cmd.Target += "?changed"
	if _, err := s.Publish(ctx, testutil.North, s.dima, cmd); !errors.Is(err, identity.ErrConflict) {
		t.Fatalf("reused key: %v", err)
	}
	checkPublication(t, s, 4, 2, 2)
	if _, err := s.GetManagedGame(ctx, testutil.North, other.ID, s.dima); err != nil {
		t.Fatal(err)
	}
	var count int
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM game WHERE team_id=$1 AND status='PUBLISHED'
		AND version=2 AND roster_version=0 AND booking_status='NOT_REQUESTED' AND capacity=6
		AND min_to_book=4 AND waitlist_enabled AND reminders->>'localTime'='12:00'`, testutil.North).Scan(&count)
	if err != nil || count != 4 {
		t.Fatalf("published settings: %d %v", count, err)
	}
	execGameSQL(t, s, `UPDATE team_member SET role='PLAYER' WHERE team_id=$1 AND user_id=$2`, testutil.North, testutil.Dima)
	cmd.Target = "/games"
	if _, err := s.Publish(ctx, testutil.North, s.dima, cmd); !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("revoked replay: %v", err)
	}
}

func TestPublishWeekFromCatalog(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	week := catalogweek.New(now)
	week.Import(t, s.Pool, "initial")
	week.Import(t, s.Pool, "initial")
	list, err := s.ListCatalog(ctx, testutil.North, s.dima, catalog.Filters{})
	if err != nil || len(list.Items) != 5 {
		t.Fatalf("catalog: %v %v", list, err)
	}
	var ids []string
	draft := func(item catalog.Suggestion) games.Command {
		return command(fmt.Sprintf(`{"catalogEventId":%q,"catalogVersion":%d,"fields":{},"joinCreator":false}`, item.ID, item.Version))
	}
	for _, item := range list.Items {
		ids = append(ids, createGame(t, s, draft(item)).Game.ID)
	}
	ids = append(ids, createGame(t, s, command(strings.Replace(draftBody, "01-01", "01-09", 1))).Game.ID)
	other, err := s.CreateDraft(ctx, testutil.Bridges, s.eva, draft(list.Items[0]))
	if err != nil {
		t.Fatal(err)
	}
	p := preview(t, s, ids...)
	cmd := confirm(p, ids...)
	pub := publish(t, s, cmd)
	if len(p.Games) != 6 || len(pub.GameIDs) != 6 || !reflect.DeepEqual(pub, publish(t, s, cmd)) {
		t.Fatalf("batch or replay: %+v", pub)
	}
	checkPublication(t, s, 6, 1, 1)

	// Even for the same catalog card, the other team needs its own preview.
	id := other.Game.ID
	if _, err := s.Publish(ctx, testutil.Bridges, s.eva, confirm(p, id)); !errors.Is(err, games.ErrVersion) {
		t.Fatalf("cross-team confirmation: %v", err)
	}
	checkPublication(t, s, 6, 1, 1)
	second, err := s.Preview(ctx, testutil.Bridges, s.eva, batch(id))
	if err != nil || second.TeamName != "Мосты" || len(second.Games) != 1 {
		t.Fatalf("second preview: %+v %v", second, err)
	}
	result, err := s.Publish(ctx, testutil.Bridges, s.eva, confirm(second, id))
	if err != nil || !slices.Equal(result.GameIDs, []string{id}) {
		t.Fatalf("second publication: %+v %v", result, err)
	}
	checkPublication(t, s, 7, 2, 1)
}

func TestPublishWeekAtomicity(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	id := createGame(t, s, command(draftBody)).Game.ID
	second := createGame(t, s, command(draftBody)).Game.ID
	p := preview(t, s, id, second)
	cmd := confirm(p, id, second)
	execGameSQL(t, s, `UPDATE team SET name='Новая команда' WHERE id=$1`, testutil.North)
	if _, err := s.Publish(ctx, testutil.North, s.dima, cmd); !errors.Is(err, games.ErrVersion) {
		t.Fatalf("renamed team: %v", err)
	}
	execGameSQL(t, s, `UPDATE team SET name='Север' WHERE id=$1`, testutil.North)
	execGameSQL(t, s, `UPDATE game SET version=version+1 WHERE id=$1`, second)
	if _, err := s.Publish(ctx, testutil.North, s.dima, cmd); !errors.Is(err, games.ErrVersion) {
		t.Fatalf("stale draft: %v", err)
	}
	execGameSQL(t, s, `UPDATE game SET version=1 WHERE id=$1`, second)
	execGameSQL(t, s, `ALTER TABLE delivery_job ADD CONSTRAINT fail_refresh CHECK (kind <> 'REFRESH_PIN')`)
	if _, err := s.Publish(ctx, testutil.North, s.dima, cmd); err == nil {
		t.Fatal("expected queue failure")
	}
	checkPublication(t, s, 0, 0, 0)
	execGameSQL(t, s, `ALTER TABLE delivery_job DROP CONSTRAINT fail_refresh`)
	execGameSQL(t, s, `UPDATE game SET details=details-'address' WHERE id=$1`, second)
	if _, err := s.Publish(ctx, testutil.North, s.dima, cmd); !errors.Is(err, games.ErrVersion) {
		t.Fatalf("changed conditions: %v", err)
	}
	var validation *games.ValidationError
	if _, err := s.Preview(ctx, testutil.North, s.dima, batch(id, second)); !errors.As(err, &validation) {
		t.Fatalf("missing address: %v", err)
	}
	if _, err := s.Preview(ctx, testutil.North, s.dima, batch(id, strings.ToUpper(id))); !errors.As(err, &validation) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := s.Preview(ctx, testutil.Bridges, s.eva, batch(id)); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("foreign id: %v", err)
	}
	if _, err := s.Preview(ctx, testutil.North, s.julia, batch(id)); !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("wrong role: %v", err)
	}
	for _, start := range []time.Time{now, time.Date(2027, 1, 14, 0, 0, 0, 0, time.FixedZone("MSK", 3*3600))} {
		execGameSQL(t, s, `UPDATE game SET starts_at=$2 WHERE id=$1`, id, start)
		if _, err := s.Preview(ctx, testutil.North, s.dima, batch(id)); !errors.As(err, &validation) {
			t.Fatalf("date %v: %v", start, err)
		}
	}
	checkPublication(t, s, 0, 0, 0)
}

func TestPublishWeekOvernight(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	// 01:00 local time. A game starting at 23:00 yesterday is still in progress.
	execGameSQL(t, s, `UPDATE team SET time_zone='Asia/Yekaterinburg' WHERE id=$1`, testutil.North)
	ongoing := createGame(t, s, command(draftBody)).Game.ID
	execGameSQL(t, s, `UPDATE game SET status='PUBLISHED', starts_at=$2 WHERE id=$1`,
		ongoing, now.Add(-2*time.Hour))
	upcoming := createGame(t, s, command(strings.Replace(draftBody, "2027-01-01T00:30", "2026-12-31T23:15", 1))).Game.ID
	p := preview(t, s, upcoming)
	if len(p.Games) != 1 || p.Games[0].ID != upcoming || strings.Contains(p.PinText, "Игра идёт") {
		t.Fatalf("unrelated ongoing game in preview: %+v", p)
	}
	s.Access.Now = func() time.Time { return now.Add(15 * time.Minute) }
	var validation *games.ValidationError
	if _, err := s.Publish(ctx, testutil.North, s.dima, confirm(p, upcoming)); !errors.As(err, &validation) || validation.Field != "fields.startsAt" {
		t.Fatalf("game started after preview: %v", err)
	}
	if _, err := s.GetManagedGame(ctx, testutil.North, upcoming, s.dima); err != nil {
		t.Fatal(err)
	}
}

func TestPublishWeekConcurrent(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	a := createGame(t, s, command(draftBody)).Game.ID
	b := createGame(t, s, command(draftBody)).Game.ID
	first := confirm(preview(t, s, a), a)
	second := confirm(preview(t, s, b), b)
	start := make(chan struct{})
	results := make(chan error, 4)
	for _, cmd := range []games.Command{first, second, first, second} {
		go func() {
			<-start
			_, err := s.Publish(ctx, testutil.North, s.dima, cmd)
			results <- err
		}()
	}
	close(start)
	for range 4 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	checkPublication(t, s, 2, 2, 2)
	checkLifecycle(t, s, `SELECT count(DISTINCT publication_id)=2 FROM delivery_job
		WHERE kind='REFRESH_PIN' AND status='PENDING'`)
}

func TestPublishWeekRoster(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	id := createGame(t, s, command(draftBody)).Game.ID
	original := publish(t, s, confirm(preview(t, s, id), id))
	next := createGame(t, s, command(draftBody)).Game.ID
	cmd := batch(next)
	p, err := s.Preview(ctx, testutil.North, s.dima, cmd)
	if err != nil {
		t.Fatal(err)
	}
	execGameSQL(t, s, `INSERT INTO registration(team_id,game_id,added_by,member_id,guest_name,status,queue_seq,left_at)
		VALUES ($1,$2,$3,NULL,'Саша','MAIN',2,NULL),($1,$2,$3,$3,NULL,'MAIN',1,NULL),
			($1,$2,$3,NULL,'Кира','WAITLIST',3,NULL),($1,$2,$3,NULL,'Ушёл','LEFT',4,now())`, testutil.North, id, memberID(t, s.Pool, testutil.North, testutil.Dima))
	execGameSQL(t, s, `UPDATE game SET roster_version=3, next_seq=5 WHERE id=$1`, id)
	execGameSQL(t, s, `UPDATE team SET schedule_revision=2 WHERE id=$1`, testutil.North)
	replay, err := s.Preview(ctx, testutil.North, s.dima, cmd)
	// Nullable RawMessage fields round-trip from nil to the literal null.
	before, _ := json.Marshal(p)
	after, _ := json.Marshal(replay)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("preview replay: %+v %v", replay, err)
	}
	current := preview(t, s, next)
	if current.PreviewVersion != p.PreviewVersion || current.PinText != p.PinText || len(current.Games) != 1 {
		t.Fatalf("another roster changed the preview: %+v", current)
	}
	items, err := s.ListManagedGames(ctx, testutil.North, s.dima, nil, nil)
	if err != nil || len(items) != 2 {
		t.Fatalf("managed games: %v %v", items, err)
	}
	for _, g := range items {
		if g.ID == id && (g.Roster.MainCount != 2 || g.Roster.WaitingCount != 1 || g.RosterVersion != 3 ||
			g.Estimate == nil || g.Estimate.GamePerPersonKopecks == nil || *g.Estimate.GamePerPersonKopecks != 105000 || !g.Actions.CanLeave) {
			t.Fatalf("stale game: %+v", g)
		}
	}
	pub := publish(t, s, confirm(p, next))
	if pub.Pin.ScheduleRevision != 3 {
		t.Fatalf("wrong revision: %+v", pub)
	}
	third := createGame(t, s, command(draftBody)).Game.ID
	stale := preview(t, s, third)
	edit := command(`{"expectedVersion":2,"confirmedStartsAt":"2027-01-01T00:30:00+03:00","fields":{"title":"Изменено"}}`)
	if _, err := s.EditGame(ctx, testutil.North, id, s.dima, edit); err != nil {
		t.Fatal(err)
	}
	publish(t, s, confirm(stale, third))
	checkPublication(t, s, 3, 4, 5)
	checkLifecycle(t, s, `SELECT count(DISTINCT publication_id)=3 AND
		bool_or(publication_id=$1 AND payload->>'reason'='edit') FROM delivery_job
		WHERE kind='REFRESH_PIN' AND status='PENDING'`, original.ID)
	message, err := s.RenderPin(ctx, testutil.North, &original.ID)
	if err != nil || !strings.Contains(message.PreviewText, "Изменено") ||
		!strings.Contains(message.PreviewText, "2/6 · Дима, Саша · легионер") ||
		!strings.Contains(message.PreviewText, "Резерв · 1 · Кира · легионер") ||
		strings.Contains(message.PreviewText, "Ушёл") || strings.Contains(message.PreviewText, "Кино") {
		t.Fatalf("wrong post after edit: %s %v", message.PreviewText, err)
	}
}

func TestPublishWeekRosterCanOverflowAtConfirmation(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	s.PinFormat = telegram.PinText
	// A full game without a reserve has only the leave button. A departure
	// adds a join button, taking this pin from 100 to 101 buttons.
	id := createGame(t, s, command(draftBody)).Game.ID
	execGameSQL(t, s, `UPDATE game SET capacity=1,min_to_book=1,waitlist_enabled=false WHERE id=$1`, id)
	execGameSQL(t, s, `INSERT INTO registration(team_id,game_id,added_by,guest_name,status,queue_seq)
		SELECT team_id,id,captain_id,'Гость','MAIN',1 FROM game WHERE id=$1`, id)
	execGameSQL(t, s, `UPDATE game SET roster_version=1, next_seq=2 WHERE id=$1`, id)
	rows, err := s.Pool.Query(ctx, `INSERT INTO game(team_id,captain_id,title,starts_at,time_zone,details,
		min_to_book,capacity,waitlist_enabled,reminders)
		SELECT team_id,captain_id,'Игра '||n,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,reminders
		FROM game CROSS JOIN generate_series(1,49) n WHERE id=$1 RETURNING id`, id)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	ids = append(ids, id)
	p := preview(t, s, ids...)
	execGameSQL(t, s, `UPDATE registration SET status='LEFT', left_at=now() WHERE game_id=$1`, id)
	execGameSQL(t, s, `UPDATE game SET roster_version=2 WHERE id=$1`, id)
	if _, err := s.Publish(ctx, testutil.North, s.dima, confirm(p, ids...)); !errors.Is(err, telegram.ErrPinOverflow) {
		t.Fatalf("missed overflow after roster change: %v", err)
	}
	checkPublication(t, s, 0, 0, 0)
}

func TestPublishWeekSize(t *testing.T) {
	s := setupGames(t)
	s.PinFormat = telegram.PinText
	ids := []string{}
	for i := range 50 {
		body := strings.Replace(draftBody, "Кино", fmt.Sprintf("%02d %s", i, strings.Repeat("🎬", 200)), 1)
		body = strings.Replace(body, "01-01", fmt.Sprintf("01-0%d", 1+(i/2)%7), 1)
		ids = append(ids, createGame(t, s, command(body)).Game.ID)
	}
	p := preview(t, s, ids[:14]...)
	if !p.Compact || strings.Count(p.PinText, "0/6") != 14 {
		t.Fatalf("compact pin: %s", p.PinText)
	}
	if _, err := s.Preview(t.Context(), testutil.North, s.dima, batch(ids...)); !errors.Is(err, telegram.ErrPinOverflow) {
		t.Fatalf("overflow: %v", err)
	}
	checkPublication(t, s, 0, 0, 0)
	publish(t, s, confirm(p, ids[:14]...))
	checkPublication(t, s, 14, 1, 1)
}

func TestPublishWeekRepair(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	id := createGame(t, s, command(strings.Replace(draftBody, `"joinCreator":false`, `"joinCreator":true`, 1))).Game.ID
	p := preview(t, s, id)
	if len(p.Warnings) != 0 || p.Games[0].Roster.MainCount != 1 || p.Games[0].MyRegistration != nil {
		t.Fatal("preview should count the creator without returning a fictitious registration")
	}
	pub := confirm(p, id)
	result := publish(t, s, pub)
	execGameSQL(t, s, `UPDATE delivery_job SET status='FAILED',last_error='denied' WHERE team_id=$1`, testutil.North)
	cmd := games.Command{Key: uuid.NewString(), Target: "/pin/repair"}
	for range 2 {
		pin, err := s.RepairPin(ctx, testutil.North, s.dima, cmd)
		if err != nil || pin.ScheduleRevision != 1 || pin.Status != "PENDING" {
			t.Fatalf("repair: %+v %v", pin, err)
		}
	}
	if !reflect.DeepEqual(result, publish(t, s, pub)) {
		t.Fatal("repair changed the publication response")
	}
	execGameSQL(t, s, `UPDATE delivery_job SET status='UNKNOWN',last_error='timeout' WHERE status='PENDING'`)
	cmd.Key = uuid.NewString()
	if _, err := s.RepairPin(ctx, testutil.North, s.dima, cmd); !errors.Is(err, games.ErrPinUnknown) {
		t.Fatalf("unsafe retry: %v", err)
	}
	checkPublication(t, s, 1, 2, 1)
}
