package games_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

const (
	draftBody = `{"fields":{"title":"Кино","startsAt":"2027-01-01T00:30:00+03:00",
		"season":"Зима 2028","format":"OFFLINE","venue":"Кафе","address":"Улица, 1",
		"organizerUrl":"https://example.org/quiz","organizerLimit":6,"note":"Текст только для карточки",
		"price":{"unit":"PER_TEAM","amountKopecks":210000,"sourceText":"2 100 ₽ за команду",
			"extra":{"kind":"MIN_ORDER","unit":"PER_PERSON","amountKopecks":50000,"description":"Минимальный заказ"}}},
		"joinCreator":false}`
	julia = "00000000-0000-4000-8000-000000000007"
	peter = "00000000-0000-4000-8000-000000000008"
)

var now = time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC)

type memberChecker struct{}

func (memberChecker) IsMember(context.Context, int64, int64) (bool, error) { return true, nil }

func gameDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := storage.Open(t.Context(), testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

type gameFixture struct {
	games.Service
	dima, eva, julia identity.Actor
}

func gameService(t *testing.T, pool *pgxpool.Pool) gameFixture {
	t.Helper()
	access := teams.Access{Pool: pool, Members: memberChecker{}, Now: func() time.Time { return now }}
	sessions := identity.Sessions{Pool: pool, Teams: access, Now: access.Now, BotToken: testutil.BotToken}
	login := func(user string) identity.Actor {
		t.Helper()
		session, err := sessions.Login(t.Context(), testutil.SignedLaunch(user, "", now), uuid.NewString(), "/api/v1/auth/telegram")
		if err != nil {
			t.Fatal(err)
		}
		caller, err := sessions.Authenticate(t.Context(), session.Token)
		if err != nil {
			t.Fatal(err)
		}
		return caller
	}
	return gameFixture{
		Service: games.Service{Pool: pool, Access: access},
		dima:    login(`{"id":5000000003,"first_name":"Дима"}`),
		eva:     login(`{"id":5000000004,"first_name":"Ева"}`),
		julia:   login(`{"id":5000000007,"first_name":"Юля"}`),
	}
}

func setupGames(t *testing.T) gameFixture {
	t.Helper()
	pool := gameDB(t)
	if err := storage.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	return gameService(t, pool)
}

func command(body string) games.Command {
	return games.Command{Key: uuid.NewString(), Target: "/games", Body: []byte(body)}
}

func createGame(t *testing.T, s gameFixture, cmd games.Command) games.Detail {
	t.Helper()
	d, err := s.CreateDraft(t.Context(), testutil.North, s.dima, cmd)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func memberID(t *testing.T, pool *pgxpool.Pool, teamID, userID string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(t.Context(), "SELECT id FROM team_member WHERE team_id = $1 AND user_id = $2",
		teamID, userID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestGameIcon(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	withIcon := func(icon string) games.Command {
		return command(strings.Replace(draftBody, `"title":`, `"icon":"`+icon+`","title":`, 1))
	}
	for _, invalid := range []string{"", "jackquiz", "https://example.org/logo.svg"} {
		_, err := s.CreateDraft(ctx, testutil.North, s.dima, withIcon(invalid))
		var validation *games.ValidationError
		if !errors.As(err, &validation) || validation.Field != "fields.icon" {
			t.Fatalf("icon %q: %v", invalid, err)
		}
	}
	game := createGame(t, s, withIcon("film")).Game
	check := func(want string) {
		t.Helper()
		var stored string
		if err := s.Pool.QueryRow(ctx, "SELECT coalesce(details->>'icon','') FROM game WHERE id=$1", game.ID).Scan(&stored); err != nil || stored != want {
			t.Fatalf("stored icon %q, want %q: %v", stored, want, err)
		}
	}
	check("film")
	for _, edit := range []struct{ body, want string }{
		{`{"expectedVersion":1,"fields":{"title":"Игра"}}`, "film"},
		{`{"expectedVersion":2,"fields":{"icon":"books"}}`, "books"},
		{`{"expectedVersion":3,"fields":{"icon":null}}`, ""},
	} {
		if _, err := s.EditGame(ctx, testutil.North, game.ID, s.dima, command(edit.body)); err != nil {
			t.Fatal(err)
		}
		check(edit.want)
	}
}

func TestGameServiceNewYearAndIndependentDrafts(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	cmd := command(draftBody)
	first := createGame(t, s, cmd)
	replay := createGame(t, s, cmd)
	if first.Game.ID != replay.Game.ID || replay.Game.Version != first.Game.Version {
		t.Fatal("retry created another draft")
	}
	cmd.Body = []byte(strings.Replace(draftBody, "Кино", "Музыка", 1))
	if _, err := s.CreateDraft(ctx, testutil.North, s.dima, cmd); !errors.Is(err, identity.ErrConflict) {
		t.Fatalf("changed request with old key: %v", err)
	}
	second := createGame(t, s, command(string(cmd.Body)))
	loc, err := time.LoadLocation(first.Game.TimeZone)
	if err != nil {
		t.Fatal(err)
	}
	c := first.Game.Conditions
	if first.Game.ID == second.Game.ID || !second.Game.Conditions.StartsAt.Equal(c.StartsAt) ||
		c.StartsAt.Year() != 2026 || c.StartsAt.In(loc).Year() != 2027 ||
		c.Season == nil || *c.Season != "Зима 2028" || first.Game.RosterVersion != 0 ||
		first.Game.Roster.MainCount != 0 || first.Game.Estimate != nil || first.Game.Captain == nil ||
		first.Management == nil || first.Management.Capacity != 6 || first.Game.BookingStatus != "NOT_REQUESTED" {
		t.Fatalf("unexpected draft or local date: %+v", first.Game)
	}
	if err := games.ValidateForPublication(c, first.Game.TimeZone, now); err != nil {
		t.Fatal(err)
	}
	copyWithoutAddress := c
	copyWithoutAddress.Address = nil
	if err := games.ValidateForPublication(copyWithoutAddress, first.Game.TimeZone, now); err == nil {
		t.Fatal("offline game with no address passed the publication check")
	}
	if err := games.ValidateForPublication(c, first.Game.TimeZone, c.StartsAt); err == nil {
		t.Fatal("game starting now passed the publication check")
	}
	invalidZone := games.ValidateForPublication(c, "Not/AZone", now)
	if invalidZone == nil {
		t.Fatal("invalid timezone passed the publication check")
	}

	update := command(`{"expectedVersion":1,"fields":{"note":null,"startsAt":"2027-01-01T02:30:00+03:00"}}`)
	edited, err := s.EditGame(ctx, testutil.North, first.Game.ID, s.dima, update)
	if err != nil || edited.Game.Version != 2 || edited.Game.RosterVersion != 0 ||
		edited.Game.Note != nil || !edited.Game.Conditions.StartsAt.Equal(c.StartsAt.Add(2*time.Hour)) {
		t.Fatalf("time change: %+v, %v", edited, err)
	}
	got, err := s.GetManagedGame(ctx, testutil.North, second.Game.ID, s.dima)
	if err != nil || got.Game.Version != 1 || got.Game.Conditions.Title != "Музыка" ||
		!got.Game.Conditions.StartsAt.Equal(c.StartsAt) || !reflect.DeepEqual(got.Game.Conditions.Price, c.Price) {
		t.Fatalf("second game changed: %+v, %v", got, err)
	}
	var timing int64
	var count int
	var leaked bool
	if err := s.Pool.QueryRow(ctx, `
		SELECT timing_version,
			(SELECT count(*) FROM audit_log WHERE entity_id = g.id),
			(SELECT bool_or(changes::text LIKE '%Текст только для карточки%') FROM audit_log WHERE entity_id = g.id)
		FROM game g WHERE id = $1`, first.Game.ID).Scan(&timing, &count, &leaked); err != nil {
		t.Fatal(err)
	}
	if timing != 2 || count != 2 || leaked {
		t.Fatalf("timing=%d, audit rows=%d, private note exposed=%t", timing, count, leaked)
	}
}

func TestGameServicePrice(t *testing.T) {
	amount, extraAmount := int64(210000), int64(50000)
	extra := games.Extra{Kind: "MIN_ORDER", Unit: "PER_PERSON", AmountKopecks: &extraAmount}
	price := games.Price{Unit: "PER_TEAM", AmountKopecks: &amount, Extra: &extra}
	zero := int64(0)
	for _, tt := range []struct {
		name        string
		price       games.Price
		main        int
		wantGame    *int64
		wantMinimum *int64
	}{
		{name: "four", price: price, main: 4, wantGame: new(int64(52500)), wantMinimum: new(int64(102500))},
		{name: "six", price: price, main: 6, wantGame: new(int64(35000)), wantMinimum: new(int64(85000))},
		{name: "unknown", price: games.Price{Unit: "UNKNOWN", Extra: &extra}, main: 4},
		{name: "free", price: games.Price{Unit: "FREE", AmountKopecks: &zero}, main: 4, wantGame: &zero},
		{name: "per person", price: games.Price{Unit: "PER_PERSON", AmountKopecks: &amount}, main: 4, wantGame: &amount},
		{name: "deposit", price: games.Price{Unit: "FREE", AmountKopecks: &zero, Extra: &games.Extra{
			Kind: "DEPOSIT", Unit: "PER_PERSON", AmountKopecks: &extraAmount,
		}}, main: 4, wantGame: &zero},
		{name: "unknown unit", price: games.Price{Unit: "FREE", AmountKopecks: &zero, Extra: &games.Extra{
			Kind: "MIN_ORDER", Unit: "UNKNOWN", AmountKopecks: &extraAmount,
		}}, main: 4, wantGame: &zero},
		{name: "round team charge up", price: price, main: 9, wantGame: new(int64(23334)), wantMinimum: new(int64(73334))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := games.EstimatePrice(tt.price, tt.main)
			want := &games.Estimate{GamePerPersonKopecks: tt.wantGame, MinimumPerPersonKopecks: tt.wantMinimum}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("price for %d main players does not match", tt.main)
			}
		})
	}
	if games.EstimatePrice(price, 0) != nil {
		t.Fatal("estimate with empty main roster must be hidden")
	}
}

func TestGameServicePermissionsAndValidation(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	created := createGame(t, s, command(draftBody))
	id := created.Game.ID
	mismatched := s.eva
	mismatched.UserID = s.dima.UserID
	if _, err := s.GetManagedGame(ctx, testutil.North, id, mismatched); !errors.Is(err, identity.ErrExpired) {
		t.Fatalf("session accepted for another user: %v", err)
	}
	if _, err := s.GetManagedGame(ctx, testutil.North, id, s.eva); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("other team's manager can see the game: %v", err)
	}
	if _, err := s.EditGame(ctx, testutil.Bridges, id, s.eva, command(`{}`)); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("other team's manager can edit the game: %v", err)
	}
	if _, err := s.CreateDraft(ctx, testutil.Bridges, s.dima, command(draftBody)); !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("player can create draft: %v", err)
	}
	if _, err := s.GetManagedGame(ctx, testutil.North, id, s.julia); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("unassigned player can see draft: %v", err)
	}
	foreign := memberID(t, s.Pool, testutil.Bridges, testutil.Eva)
	for name, fields := range map[string]string{
		"foreign captain":     `"captainId":"` + foreign + `"`,
		"zero minimum":        `"minToBook":0`,
		"below minimum":       `"capacity":3`,
		"above organizer":     `"capacity":7`,
		"http":                `"organizerUrl":"http://example.org"`,
		"no timezone":         `"startsAt":"2027-01-01T00:30:00"`,
		"end before start":    `"endsAt":"2026-12-31T12:00:00Z"`,
		"unknown with amount": `"price":{"unit":"UNKNOWN","amountKopecks":0,"sourceText":null,"extra":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"expectedVersion":1,"fields":{` + fields + `}}`
			var validation *games.ValidationError
			if _, err := s.EditGame(ctx, testutil.North, id, s.dima, command(body)); !errors.As(err, &validation) {
				t.Fatalf("expected validation error, got %v", err)
			}
		})
	}
	juliaID := memberID(t, s.Pool, testutil.North, julia)
	peterID := memberID(t, s.Pool, testutil.North, peter)
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO captain_task(team_id, game_id, assignee_id, kind, reason_key)
		VALUES ($1, $2, $3, 'BOOK_NOW', 'transfer-test')`, testutil.North, id, created.Game.Captain.MemberID)
	if err != nil {
		t.Fatal(err)
	}
	firstTransfer := command(`{"expectedVersion":1,"fields":{"captainId":"` + juliaID + `"}}`)
	assigned, err := s.EditGame(ctx, testutil.North, id, s.dima, firstTransfer)
	if err != nil || assigned.Game.Captain == nil || assigned.Game.Captain.MemberID != juliaID ||
		assigned.Game.Roster.MainCount != 0 || assigned.Game.RosterVersion != 0 {
		t.Fatalf("assignment incorrectly changed the roster: %+v, %v", assigned, err)
	}
	if _, err := s.GetManagedGame(ctx, testutil.North, id, s.julia); err != nil {
		t.Fatalf("assigned captain cannot manage: %v", err)
	}
	secondTransfer := command(`{"expectedVersion":2,"fields":{"captainId":"` + peterID + `"}}`)
	if _, err := s.EditGame(ctx, testutil.North, id, s.julia, secondTransfer); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EditGame(ctx, testutil.North, id, s.julia, secondTransfer); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("former captain retained edit rights on retry: %v", err)
	}
	var assignee string
	if err := s.Pool.QueryRow(ctx, "SELECT assignee_id FROM captain_task WHERE game_id = $1", id).
		Scan(&assignee); err != nil || assignee != peterID {
		t.Fatalf("open task did not transfer: %s, %v", assignee, err)
	}
	var joinCreator *string
	intent := createGame(t, s, command(strings.Replace(draftBody, `"joinCreator":false`, `"joinCreator":true`, 1)))
	if err := s.Pool.QueryRow(ctx, "SELECT join_creator_id FROM game WHERE id = $1", intent.Game.ID).
		Scan(&joinCreator); err != nil || joinCreator == nil || *joinCreator != created.Game.Captain.MemberID ||
		intent.Game.Roster.MainCount != 0 || intent.Game.RosterVersion != 0 {
		t.Fatalf("join intent changed a draft roster or was lost: %+v, %v", intent, err)
	}
}

func TestEditOrganizerLimit(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	id := createGame(t, s, command(draftBody)).Game.ID
	edit := func(version, fields string) games.Command {
		return command(`{"expectedVersion":` + version + `,"fields":{` + fields + `}}`)
	}
	for _, change := range []string{
		`"organizerLimit":null,"capacity":8`,
		`"organizerLimit":7`,
		`"organizerLimit":8,"limitCorrectionReason":"  "`,
	} {
		var validation *games.ValidationError
		if _, err := s.EditGame(ctx, testutil.North, id, s.dima, edit("1", change)); !errors.As(err, &validation) ||
			validation.Field != "fields.limitCorrectionReason" {
			t.Fatalf("unexplained change %s: %v", change, err)
		}
	}
	raise := edit("1", `"organizerLimit":8,"capacity":8,"limitCorrectionReason":"Дополнительный стол"`)
	for range 2 {
		if _, err := s.EditGame(ctx, testutil.North, id, s.dima, raise); err != nil {
			t.Fatal(err)
		}
	}
	execGameSQL(t, s, "UPDATE game SET status='PUBLISHED' WHERE id=$1", id)
	const published = `{"expectedVersion":2,"confirmedStartsAt":"2027-01-01T00:30:00+03:00","fields":{"organizerLimit":null`
	if _, err := s.EditGame(ctx, testutil.North, id, s.dima, command(published+`}}`)); err == nil {
		t.Fatal("removing the limit reused the previous correction reason")
	}
	remove := command(published + `,"limitCorrectionReason":"Ограничение снято"}}`)
	if _, err := s.EditGame(ctx, testutil.North, id, s.dima, remove); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT organizer_limit IS NULL AND limit_correction_reason='Ограничение снято'
		AND version=3 AND (SELECT count(*) FROM audit_log WHERE entity_id=$1)=3
		AND EXISTS(SELECT FROM audit_log WHERE entity_id=$1 AND action='GAME_DRAFT_EDITED'
			AND changes @> '{"previousOrganizerLimit":6,"organizerLimit":8,"limitCorrectionReason":"Дополнительный стол"}')
		AND EXISTS(SELECT FROM audit_log WHERE entity_id=$1 AND action='GAME_EDITED'
			AND changes @> '{"previousOrganizerLimit":8,"organizerLimit":null,"limitCorrectionReason":"Ограничение снято"}')
		FROM game WHERE id=$1`, id).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("missing organizer limit history: %v", err)
	}
}

func TestGameServiceConcurrentEdits(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	created := createGame(t, s, command(draftBody))
	id := created.Game.ID

	start := make(chan struct{})
	results := make(chan error, 2)
	commands := []games.Command{
		command(`{"expectedVersion":1,"fields":{"note":"Первое изменение"}}`),
		command(`{"expectedVersion":1,"fields":{"note":"Второе изменение"}}`),
	}
	for _, cmd := range commands {
		go func() {
			<-start
			_, err := s.EditGame(ctx, testutil.North, id, s.dima, cmd)
			results <- err
		}()
	}
	close(start)
	succeeded, conflicted := 0, 0
	for range commands {
		switch err := <-results; {
		case err == nil:
			succeeded++
		case errors.Is(err, games.ErrVersion):
			conflicted++
		default:
			t.Fatalf("unexpected concurrent response: %v", err)
		}
	}
	stored, err := s.GetManagedGame(ctx, testutil.North, id, s.dima)
	if err != nil || succeeded != 1 || conflicted != 1 || stored.Game.Version != 2 ||
		stored.Game.RosterVersion != 0 || stored.Game.Note == nil {
		t.Fatalf("concurrent edit: success=%d conflicts=%d game=%+v err=%v", succeeded, conflicted, stored.Game, err)
	}
	var timing int64
	if err := s.Pool.QueryRow(ctx, "SELECT timing_version FROM game WHERE id = $1", id).Scan(&timing); err != nil || timing != 1 {
		t.Fatalf("note edit changed timing version: %d, %v", timing, err)
	}
}

func TestGameServiceDefaultsAndHistory(t *testing.T) {
	s := setupGames(t)
	ctx := t.Context()
	var deliveryFKValidated bool
	if err := s.Pool.QueryRow(ctx, `
		SELECT convalidated FROM pg_constraint WHERE conname = 'delivery_job_team_game_fk'`).
		Scan(&deliveryFKValidated); err != nil || !deliveryFKValidated {
		t.Fatalf("delivery FK should be fully validated on a clean database: %v, %v", deliveryFKValidated, err)
	}
	captain := memberID(t, s.Pool, testutil.North, julia)
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO team_settings(team_id, min_to_book, capacity, waitlist_enabled, deadline_minutes_before_start)
		VALUES ($1, 2, 7, false, 60)`, testutil.North)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Pool.Exec(ctx, `
		INSERT INTO quiz_template(team_id, key, organizer, series, captain_id, defaults)
		VALUES ($1, 'film', 'Клуб', 'Кино', $2, '{"capacity":6,"showPrice":false}')`, testutil.North, captain)
	if err != nil {
		t.Fatal(err)
	}
	created := createGame(t, s, command(`{"templateKey":"film","joinCreator":false,
		"fields":{"title":"Кино","startsAt":"2027-01-01T00:30:00+03:00","capacity":5,"organizer":"Вручную"}}`))
	game := created.Game
	if game.Captain == nil || game.Captain.MemberID != captain || game.MinToBook != 2 ||
		game.WaitlistEnabled || created.Management == nil || created.Management.Capacity != 5 ||
		created.Management.BookingDeadlineAt == nil ||
		!created.Management.BookingDeadlineAt.Equal(game.Conditions.StartsAt.Add(-time.Hour)) ||
		game.Conditions.Organizer == nil || *game.Conditions.Organizer != "Вручную" ||
		game.Conditions.Price.Unit != "UNKNOWN" || game.Conditions.Price.AmountKopecks != nil {
		t.Fatalf("defaults or explicit overrides lost: %+v", created)
	}
	from, to := game.Conditions.StartsAt, game.Conditions.StartsAt.Add(time.Hour)
	items, err := s.ListManagedGames(ctx, testutil.North, s.dima, &from, &to)
	if err != nil || len(items) != 1 || items[0].ID != game.ID || items[0].Captain == nil ||
		items[0].Captain.MemberID != captain {
		t.Fatalf("unexpected management list: %+v, %v", items, err)
	}
	// A later settings change leaves the copy in the game alone.
	if _, err := s.Pool.Exec(ctx, "UPDATE quiz_template SET series = 'Новая серия' WHERE team_id = $1", testutil.North); err != nil {
		t.Fatal(err)
	}
	detail, err := s.GetManagedGame(ctx, testutil.North, game.ID, s.dima)
	if err != nil || detail.Game.Conditions.Series == nil || *detail.Game.Conditions.Series != "Кино" {
		t.Fatalf("changing a template changed a saved game: %+v, %v", detail, err)
	}
	// The cancellation operation belongs to a later task. Check the draft
	// endpoint against the stored state and frozen roster it will produce.
	if _, err := s.Pool.Exec(ctx, `
		UPDATE game SET status = 'CANCELLED', archived_at = now(), roster_frozen_at = now(),
			cancellation_reason = 'Отмена', roster_snapshot = '{"captain":null,"lineup":{"main":[],"waitlist":[]}}'
		WHERE id = $1`, game.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EditGame(ctx, testutil.North, game.ID, s.dima,
		command(`{"expectedVersion":1,"fields":{"title":"Изменено"}}`)); !errors.Is(err, games.ErrState) {
		t.Fatalf("archived game can be edited: %v", err)
	}
	if _, err := s.ListManagedGames(ctx, testutil.North, s.julia, nil, nil); !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("a player can access team management: %v", err)
	}
}
