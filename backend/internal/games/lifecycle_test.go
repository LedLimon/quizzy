package games_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func checkLifecycle(t *testing.T, s gameFixture, query string, args ...any) {
	t.Helper()
	var ok bool
	if err := s.Pool.QueryRow(t.Context(), query, args...).Scan(&ok); err != nil || !ok {
		t.Fatalf("lifecycle invariant failed: %v\n%s", err, query)
	}
}

// A guest in each list, a former participant and two waiters in queue
// order (not alphabetical order). Do not rely on the host's roster clock.
func seedLineup(t *testing.T, s gameFixture, id string) {
	t.Helper()
	execGameSQL(t, s, `INSERT INTO registration(team_id,game_id,member_id,guest_name,added_by,status,queue_seq,left_at)
		SELECT g.team_id,g.id,m.id,r.guest,g.captain_id,r.status,r.seq,CASE WHEN r.status='LEFT' THEN now() END
		FROM game g CROSS JOIN (VALUES
			(5,'WAITLIST','Аня',NULL), (1,'LEFT',NULL,'Дима'), (3,'MAIN','Маша',NULL),
			(2,'MAIN',NULL,'Юля'), (4,'WAITLIST',NULL,'Петя')) r(seq,status,guest,member)
		LEFT JOIN team_member m ON m.team_id=$2 AND m.display_name=r.member
		WHERE g.id=$1`, id, testutil.North)
	execGameSQL(t, s, `UPDATE game SET next_seq=6, roster_version=5, min_to_book=2, capacity=2 WHERE id=$1`, id)
	execGameSQL(t, s, `INSERT INTO captain_task(team_id,game_id,kind,reason_key)
		SELECT team_id,id,k,k||id FROM game CROSS JOIN unnest(ARRAY['BOOK_NOW','LOW_ROSTER']) k WHERE id=$1`, id)
}

const pendingOffer = "00000000-0000-4000-8000-000000000120"

func seedOffer(t *testing.T, s gameFixture, id string) {
	t.Helper()
	execGameSQL(t, s, "UPDATE game SET capacity=3 WHERE id=$1", id)
	execGameSQL(t, s, "UPDATE registration SET seat_offer_id=$2,seat_offered_at=now() WHERE game_id=$1 AND queue_seq=4", id, pendingOffer)
}

func assertClosed(t *testing.T, s gameFixture, id string) {
	t.Helper()
	checkLifecycle(t, s, "SELECT count(seat_offer_id)=0 FROM registration WHERE game_id=$1", id)
	ctx := t.Context()
	update := command(`{"expectedVersion":2,"confirmedStartsAt":"2027-01-01T00:30:00+03:00","fields":{"venue":"Новая"}}`)
	if _, err := s.EditGame(ctx, testutil.North, id, s.dima, update); !errors.Is(err, games.ErrState) {
		t.Fatalf("edit after freeze: %v", err)
	}
	if _, err := s.SetBooking(ctx, testutil.North, id, s.dima, command(`{}`)); !errors.Is(err, games.ErrState) {
		t.Fatalf("booking after freeze: %v", err)
	}
	svc := roster.Service{DB: s.Pool, Access: s.Access}
	cmd := func(user string) roster.Command {
		return roster.Command{TeamID: testutil.North, GameID: id, Caller: roster.Callback(user), Key: uuid.NewString()}
	}
	var registration string
	if err := s.Pool.QueryRow(ctx, "SELECT id FROM registration WHERE game_id=$1 AND queue_seq=4", id).Scan(&registration); err != nil {
		t.Fatal(err)
	}
	_, join := svc.Join(ctx, roster.JoinCommand{Command: cmd(testutil.Dima)})
	_, leave := svc.Leave(ctx, roster.LeaveCommand{Command: cmd(peter), RegistrationID: registration})
	_, remove := svc.Leave(ctx, roster.LeaveCommand{Command: cmd(testutil.Dima), RegistrationID: registration, Reason: "OTHER"})
	_, limit := svc.ChangeLimits(ctx, roster.LimitsCommand{Command: cmd(testutil.Dima), ExpectedVersion: 2, Capacity: 6, WaitlistEnabled: true})
	_, answer := svc.AnswerOffer(ctx, roster.AnswerCommand{
		OfferCommand: roster.OfferCommand{Command: cmd(peter), OfferID: pendingOffer}, Answer: "ACCEPT"})
	_, pass := svc.PassOffer(ctx, roster.OfferCommand{Command: cmd(testutil.Dima), OfferID: pendingOffer})
	if items, err := svc.SeatOffers(ctx, cmd(testutil.Dima)); err != nil || len(items) != 0 {
		t.Fatalf("offers after freeze: %+v %v", items, err)
	}
	for _, err := range []error{join, leave, remove, limit, answer, pass} {
		if !errors.Is(err, roster.ErrClosed) {
			t.Fatalf("registration mutation after freeze: %v", err)
		}
	}
	for _, query := range []string{
		`UPDATE game SET starts_at=starts_at+interval '1 day' WHERE id=$1`,
		`UPDATE game SET roster_snapshot='{}' WHERE id=$1`,
		`UPDATE registration SET guest_name='Замена' WHERE game_id=$1 AND queue_seq=3`,
		`UPDATE registration SET seat_offer_id=gen_random_uuid(),seat_offered_at=now() WHERE game_id=$1 AND queue_seq=4`,
		`DELETE FROM registration WHERE game_id=$1 AND status='LEFT'`,
		`INSERT INTO registration(team_id,game_id,guest_name,added_by,status,queue_seq)
		 SELECT team_id,id,'Ещё гость',captain_id,'MAIN',6 FROM game WHERE id=$1`,
	} {
		if _, err := s.Pool.Exec(ctx, query, id); err == nil {
			t.Fatalf("unprotected history: %s", query)
		}
	}
}

func TestGameLifecycleBusyTeam(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	first := createGame(t, s, command(draftBody)).Game
	second, err := s.CreateDraft(ctx, testutil.Bridges, s.eva, command(draftBody))
	if err != nil {
		t.Fatal(err)
	}
	execGameSQL(t, s, "UPDATE game SET status='PUBLISHED', starts_at=starts_at-interval '1 minute' WHERE id=$1", first.ID)
	execGameSQL(t, s, "UPDATE game SET status='PUBLISHED' WHERE id=$1", second.Game.ID)
	s.Access.Now = func() time.Time { return first.Conditions.StartsAt.Add(4 * time.Hour) }

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT id FROM team WHERE id=$1 FOR UPDATE", testutil.North); err != nil {
		t.Fatal(err)
	}
	pass, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.ProcessLifecycle(pass); err != nil {
		t.Fatal(err)
	}
	checkLifecycle(t, s, "SELECT status='FINISHED' FROM game WHERE id=$1", second.Game.ID)
	checkLifecycle(t, s, "SELECT status='PUBLISHED' FROM game WHERE id=$1", first.ID)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessLifecycle(ctx); err != nil {
		t.Fatal(err)
	}
	checkLifecycle(t, s, "SELECT status='FINISHED' FROM game WHERE id=$1", first.ID)
}

func TestGameLifecycleStartRestartFinish(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	clock := now
	s.Access.Now = func() time.Time { return clock }
	s.MiniAppURL = "https://t.me/quizzy_bot/quiz"
	g := createGame(t, s, command(draftBody)).Game
	id, start := g.ID, g.Conditions.StartsAt
	pub := publish(t, s, confirm(preview(t, s, id), id))
	seedLineup(t, s, id)
	seedOffer(t, s, id)
	execGameSQL(t, s, "UPDATE app_session SET expires_at=$1", now.AddDate(0, 2, 0))

	advance := func(at time.Time) {
		t.Helper()
		clock = at
		// New service, shared database. Race two independent recovery passes.
		results := make(chan error, 2)
		for range 2 {
			go func() {
				worker := games.Service{Pool: s.Pool, Access: teams.Access{Now: s.Access.Now}}
				results <- worker.ProcessLifecycle(ctx)
			}()
		}
		for range 2 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
	}
	advance(start.Add(-time.Microsecond))
	checkLifecycle(t, s, "SELECT roster_frozen_at IS NULL FROM game WHERE id=$1", id)
	advance(start)
	checkLifecycle(t, s, `SELECT roster_frozen_at=starts_at AND archived_at IS NULL AND status='PUBLISHED'
		AND roster_snapshot->'conditions'->'price'->>'amountKopecks'='210000'
		AND roster_snapshot->'captain'->>'displayName'='Дима' FROM game WHERE id=$1`, id)
	assertClosed(t, s, id)
	var original string
	if err := s.Pool.QueryRow(ctx, "SELECT roster_snapshot::text FROM game WHERE id=$1", id).Scan(&original); err != nil {
		t.Fatal(err)
	}
	execGameSQL(t, s, `UPDATE team_member SET display_name='Другое имя', active=user_id<>$2
		WHERE team_id=$1 AND user_id IN ($2,$3)`, testutil.North, julia, testutil.Dima)
	advance(start.Add(3*time.Hour - time.Microsecond))
	card, err := s.GetGame(ctx, testutil.North, id, s.dima)
	if err != nil || card.Game.Status != "PUBLISHED" || card.Lineup == nil || card.Snapshot != nil ||
		card.Game.Actions.CanLeave || card.Game.Actions.CanJoin || card.Game.Captain.DisplayName != "Дима" ||
		len(card.Lineup.Main) != 2 || card.Lineup.Main[0].DisplayName != "Юля" || card.Lineup.Main[1].DisplayName != "Маша" ||
		card.Lineup.Main[1].MemberID != nil || len(card.Lineup.Waitlist) != 2 ||
		card.Lineup.Waitlist[0].DisplayName != "Петя" || card.Lineup.Waitlist[1].DisplayName != "Аня" {
		t.Fatalf("playing: %+v %v", card, err)
	}
	pin, err := s.RenderPin(ctx, testutil.North, &pub.ID)
	if err != nil || !strings.Contains(pin.PreviewText, "Игра идёт") || !strings.Contains(pin.PreviewText, "Юля") ||
		strings.Contains(pin.PreviewText, "Другое имя") {
		t.Fatalf("in-progress pin: %s %v", pin.PreviewText, err)
	}
	end := start.Add(3 * time.Hour)
	advance(end)
	advance(end.AddDate(0, 1, 0))
	checkLifecycle(t, s, `SELECT status='FINISHED' AND archived_at=$2 AND roster_snapshot=$3::jsonb AND version=3
		AND roster_version=5 AND (SELECT count(*) FROM registration WHERE game_id=$1)=5
		AND (SELECT count(*) FROM registration WHERE game_id=$1 AND status='LEFT')=1
		AND NOT EXISTS(SELECT FROM captain_task WHERE game_id=$1 AND status='OPEN')
		AND (SELECT schedule_revision FROM team WHERE id=g.team_id)=3
		AND (SELECT count(*) FROM delivery_job WHERE kind='REFRESH_PIN')=3 FROM game g WHERE id=$1`, id, end, original)
	finished, err := s.GetGame(ctx, testutil.North, id, s.dima)
	if err != nil || finished.Lineup != nil || finished.Snapshot == nil || !finished.Snapshot.FrozenAt.Equal(start) ||
		!reflect.DeepEqual(finished.Snapshot.Lineup, *card.Lineup) || finished.Game.Captain.DisplayName != "Дима" ||
		!strings.Contains(string(finished.Game.MyRegistration), "LEFT") {
		t.Fatalf("history: %+v %v", finished, err)
	}
	if _, err := s.GetGame(ctx, testutil.North, id, s.julia); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("inactive participant: %v", err)
	}
	pin, err = s.RenderPin(ctx, testutil.North, &pub.ID)
	if err != nil || strings.Contains(pin.PreviewText, "Кино") {
		t.Fatalf("archived pin: %s %v", pin.PreviewText, err)
	}
	assertClosed(t, s, id)
}

func TestGameLifecycleMissedStartAndLateCancellation(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	clock := now
	s.Access.Now = func() time.Time { return clock }
	captain := memberID(t, s.Pool, testutil.North, julia)
	firstBody := strings.Replace(draftBody, `"season"`, `"endsAt":"2027-01-01T01:00:00+03:00","captainId":"`+captain+`","season"`, 1)
	first := createGame(t, s, command(firstBody)).Game
	late := createGame(t, s, command(draftBody)).Game.ID
	missed := createGame(t, s, command(draftBody)).Game.ID
	ids := []string{first.ID, late, missed}
	publish(t, s, confirm(preview(t, s, ids...), ids...))
	for _, id := range ids {
		seedLineup(t, s, id)
	}
	execGameSQL(t, s, "UPDATE app_session SET expires_at=$1", now.AddDate(0, 2, 0))
	clock = *first.Conditions.EndsAt
	// The captain left during downtime, after kickoff and before catch-up.
	execGameSQL(t, s, `UPDATE team_member SET active=false, revoked_before=$2, revoked_version=version+1
		WHERE id=$1`, captain, first.Conditions.StartsAt.Add(time.Minute))
	cancel := func(id string) (games.Detail, error) {
		return s.CancelGame(ctx, testutil.North, id, s.dima, command(`{"expectedVersion":2,"reason":null}`))
	}
	if _, err := cancel(first.ID); !errors.Is(err, games.ErrState) {
		t.Fatalf("cancellation at end: %v", err)
	}
	card, err := cancel(missed)
	if err != nil || !card.Snapshot.FrozenAt.Equal(first.Conditions.StartsAt) || !card.Game.ArchivedAt.Equal(clock) {
		t.Fatalf("missed kickoff during cancellation: %+v %v", card, err)
	}
	if err := s.ProcessLifecycle(ctx); err != nil {
		t.Fatal(err)
	}
	checkLifecycle(t, s, `SELECT status='FINISHED' AND roster_frozen_at=starts_at AND archived_at=ends_at
		AND roster_snapshot->'captain'->>'displayName'='Юля'
		AND jsonb_array_length(roster_snapshot->'lineup'->'waitlist')=2 FROM game WHERE id=$1`, first.ID)
	execGameSQL(t, s, `UPDATE team_member SET display_name='После старта' WHERE team_id=$1`, testutil.North)
	clock = clock.Add(time.Hour)
	card, err = cancel(late)
	if err != nil || card.Game.CancellationReason != nil || !card.Snapshot.FrozenAt.Equal(first.Conditions.StartsAt) ||
		card.Snapshot.Captain.DisplayName != "Дима" || card.Snapshot.Lineup.Main[0].DisplayName != "Юля" {
		t.Fatalf("late cancellation replaced kickoff: %+v %v", card, err)
	}
}

func TestGameLifecycleRescheduleAndCancelOne(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	s.MiniAppURL = "https://t.me/quizzy_bot/quiz"
	body := strings.Replace(draftBody, "2027-01-01T00:30", "2027-01-03T19:30", 1)
	body = strings.Replace(body, `"season"`, `"bookingDeadlineAt":"2027-01-02T13:00:00Z",
		"reminders":{"localTime":"12:00","dayBefore":true,"twoHoursBefore":true},"season"`, 1)
	id := createGame(t, s, command(body)).Game.ID
	secondBody := strings.NewReplacer("Кино", "Музыка", "2027-01-03T19:30", "2027-01-04T19:30").Replace(body)
	other := createGame(t, s, command(secondBody)).Game.ID
	pub := publish(t, s, confirm(preview(t, s, id, other), id, other))
	seedLineup(t, s, id)
	seedLineup(t, s, other)
	checkLifecycle(t, s, `SELECT count(*)=6 AND count(*) FILTER(WHERE kind='REMINDER')=3
		AND bool_and(payload->>'timingVersion'='1') FROM delivery_job WHERE game_id=$1`, id)
	execGameSQL(t, s, `UPDATE delivery_job SET status='LEASED', lease_until=now()+interval '1 minute'
		WHERE game_id=$1 AND payload->>'ruleId'='localTime'`, id)
	edit := command(`{"expectedVersion":2,"confirmedStartsAt":"2027-01-03T16:30:00Z",
		"fields":{"startsAt":"2027-01-04T18:00:00+03:00","venue":"Бар","address":"Улица, 2",
		"price":{"unit":"PER_PERSON","amountKopecks":100000,"sourceText":null,"extra":null},
		"note":"Не для чата"}}`)
	for range 2 {
		if _, err := s.EditGame(ctx, testutil.North, id, s.dima, edit); err != nil {
			t.Fatal(err)
		}
	}
	checkLifecycle(t, s, `SELECT count(*) FILTER(WHERE status='SUPERSEDED' AND lease_until IS NULL)=6
		AND count(*) FILTER(WHERE status='PENDING' AND payload->>'timingVersion'='2')=6
		AND count(*) FILTER(WHERE status='PENDING' AND run_at='2027-01-04 09:00Z')=1
		AND count(*) FILTER(WHERE status='PENDING' AND run_at='2027-01-04 13:00Z')=1
		AND count(*) FILTER(WHERE status='PENDING' AND run_at='2027-01-03 15:00Z')=2
		FROM delivery_job WHERE game_id=$1 AND kind IN ('REMINDER','BOOKING_CHECK')`, id)
	checkLifecycle(t, s, `SELECT count(*)=1 AND bool_and(
		payload->'previous'->>'startsAt'='2027-01-03T16:30:00Z' AND payload->'current'->>'startsAt'='2027-01-04T15:00:00Z'
		AND payload->'previous'->>'venue'='Кафе' AND payload->'current'->>'venue'='Бар'
		AND payload->'previous'->>'address'='Улица, 1' AND payload->'current'->>'address'='Улица, 2'
		AND payload->'previous'->'price'->>'amountKopecks'='210000'
		AND payload->'current'->'price'->>'amountKopecks'='100000' AND payload::text NOT LIKE '%чата%')
		FROM delivery_job WHERE game_id=$1 AND kind='GAME_CHANGED'`, id)
	for i, fields := range []string{`"venue":"Новое место"`, `"price":{"unit":"FREE","amountKopecks":0,"sourceText":null,"extra":null}`, `"note":null`} {
		cmd := command(fmt.Sprintf(`{"expectedVersion":%d,"confirmedStartsAt":"2027-01-04T15:00:00Z","fields":{%s}}`, 3+i, fields))
		if _, err := s.EditGame(ctx, testutil.North, id, s.dima, cmd); err != nil {
			t.Fatal(err)
		}
	}
	checkLifecycle(t, s, `SELECT timing_version=4 AND version=6
		AND (SELECT count(*) FROM delivery_job WHERE game_id=$1 AND kind='GAME_CHANGED')=3
		FROM game WHERE id=$1`, id)

	seedOffer(t, s, id)
	cancel := command(`{"expectedVersion":6,"reason":"Площадка закрыта"}`)
	if _, err := s.CancelGame(ctx, testutil.North, id, s.julia, cancel); !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("unauthorized cancellation: %v", err)
	}
	// Force a failure after the freeze, task closure and notice. Retry
	// the same command after verifying that all effects rolled back.
	execGameSQL(t, s, `ALTER TABLE delivery_job ADD CONSTRAINT block_pin CHECK(kind<>'REFRESH_PIN') NOT VALID`)
	if _, err := s.CancelGame(ctx, testutil.North, id, s.dima, cancel); err == nil {
		t.Fatal("expected queue failure")
	}
	execGameSQL(t, s, "ALTER TABLE delivery_job DROP CONSTRAINT block_pin")
	checkLifecycle(t, s, `SELECT status='PUBLISHED' AND roster_snapshot IS NULL AND version=6
		AND EXISTS (SELECT FROM registration WHERE game_id=$1 AND seat_offer_id IS NOT NULL)
		AND (SELECT count(*) FROM captain_task WHERE game_id=$1 AND status='OPEN')=2
		AND (SELECT count(*) FROM delivery_job WHERE game_id=$1 AND kind='REMINDER' AND status='PENDING')=3
		FROM game WHERE id=$1`, id)
	card, err := s.CancelGame(ctx, testutil.North, id, s.dima, cancel)
	if err != nil || card.Snapshot == nil || !card.Snapshot.FrozenAt.Equal(now) || *card.Game.CancellationReason != "Площадка закрыта" ||
		card.Game.Roster.MainCount != 2 || card.Game.Roster.WaitingCount != 2 || card.Game.Actions != (games.Actions{}) {
		t.Fatalf("early cancellation: %+v %v", card, err)
	}
	execGameSQL(t, s, `UPDATE team_member SET active=false,display_name='Бывший игрок' WHERE team_id=$1 AND user_id=$2`, testutil.North, julia)
	replay, err := s.CancelGame(ctx, testutil.North, id, s.dima, cancel)
	if err != nil || !reflect.DeepEqual(replay.Snapshot, card.Snapshot) {
		t.Fatalf("replay changed snapshot: %+v %v", replay, err)
	}
	checkLifecycle(t, s, `SELECT (SELECT count(*) FROM delivery_job WHERE game_id=$1 AND status='PENDING')=1
		AND EXISTS(SELECT FROM delivery_job WHERE game_id=$1 AND kind='GAME_CANCELLED' AND payload->>'reason'='Площадка закрыта'
			AND payload->>'cancelledBy'=$3)
		AND (SELECT count(*) FROM audit_log WHERE entity_id=$1 AND action='GAME_CANCELLED')=1
		AND NOT EXISTS(SELECT FROM captain_task WHERE game_id=$1 AND status='OPEN')
		AND (SELECT count(*) FROM captain_task WHERE game_id=$2 AND status='OPEN')=2
		AND (SELECT count(*) FROM delivery_job WHERE game_id=$2 AND status='PENDING')=6
		AND EXISTS(SELECT FROM game WHERE id=$2 AND status='PUBLISHED' AND version=2 AND roster_frozen_at IS NULL)`,
		id, other, card.Game.Captain.MemberID)
	pin, err := s.RenderPin(ctx, testutil.North, &pub.ID)
	if err != nil || strings.Contains(pin.PreviewText, "Кино") || !strings.Contains(pin.PreviewText, "Музыка") {
		t.Fatalf("wrong pin: %s %v", pin.PreviewText, err)
	}
	assertClosed(t, s, id)
}

func TestGameLifecycleConcurrentEditAndCancel(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	id := createGame(t, s, command(draftBody)).Game.ID
	publish(t, s, confirm(preview(t, s, id), id))
	start := make(chan struct{})
	cancelled, edited := make(chan error, 1), make(chan error, 1)
	go func() {
		<-start
		_, err := s.CancelGame(ctx, testutil.North, id, s.dima, command(`{"expectedVersion":2,"reason":null}`))
		cancelled <- err
	}()
	go func() {
		<-start
		_, err := s.EditGame(ctx, testutil.North, id, s.dima, command(`{"expectedVersion":2,
			"confirmedStartsAt":"2027-01-01T00:30:00+03:00","fields":{"venue":"Бар"}}`))
		edited <- err
	}()
	close(start)
	c, e := <-cancelled, <-edited
	switch {
	case c == nil && errors.Is(e, games.ErrState):
		checkLifecycle(t, s, `SELECT status='CANCELLED' AND version=3 AND roster_snapshot->'conditions'->>'venue'='Кафе'
			AND NOT EXISTS (SELECT FROM delivery_job WHERE kind='GAME_CHANGED') FROM game WHERE id=$1`, id)
	case e == nil && errors.Is(c, games.ErrVersion):
		checkLifecycle(t, s, `SELECT status='PUBLISHED' AND version=3 AND details->>'venue'='Бар'
			AND roster_snapshot IS NULL AND NOT EXISTS (SELECT FROM delivery_job WHERE kind='GAME_CANCELLED') FROM game WHERE id=$1`, id)
	default:
		t.Fatalf("cancel=%v edit=%v", c, e)
	}
}
