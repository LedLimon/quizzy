package roster_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func answer(id, user, offer, decision string) roster.AnswerCommand {
	return roster.AnswerCommand{OfferCommand: roster.OfferCommand{Command: command(id, user), OfferID: offer}, Answer: decision}
}

func TestRosterConcurrencyOffer(t *testing.T) {
	pool, svc := database(t)
	ctx := t.Context()
	id := game(t, pool, 1)
	exec(t, pool, "UPDATE game SET starts_at=clock_timestamp()+interval '30 minutes' WHERE id=$1", id)
	main := join(t, svc, roster.JoinCommand{Command: command(id, testutil.Dima)})
	head := join(t, svc, roster.JoinCommand{Command: command(id, julia)}).Registration.ID
	next := join(t, svc, roster.JoinCommand{Command: command(id, peter)}).Registration.ID
	leave(t, svc, roster.LeaveCommand{Command: command(id, testutil.Dima), RegistrationID: main.Registration.ID, Reason: "OTHER"})
	held := offers(t, pool, id)[head]
	// Both Mini App commands refer to the original hold. Rotate the
	// Telegram buttons while the first send is still pending.
	for range 2 {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return teams.MigrateChat(ctx, tx, -1000000000001, -1000000009991)
		}); err != nil {
			t.Fatal(err)
		}
	}
	button := offers(t, pool, id)[head]
	if button == "" || button == held {
		t.Fatal("expected a new delivery key for the same hold")
	}
	accept := answer(id, julia, held, "ACCEPT")
	pass := roster.OfferCommand{Command: command(id, testutil.Dima), OfferID: held}
	start := make(chan struct{})
	accepted, passed := make(chan error, 1), make(chan error, 1)
	go func() {
		<-start
		_, err := svc.AnswerOffer(ctx, accept)
		accepted <- err
	}()
	go func() {
		<-start
		_, err := svc.PassOffer(ctx, pass)
		passed <- err
	}()
	close(start)
	a, p := <-accepted, <-passed
	if !(a == nil && errors.Is(p, roster.ErrStaleOffer) || p == nil && errors.Is(a, roster.ErrStaleOffer)) {
		t.Fatalf("accept=%v pass=%v", a, p)
	}
	// Replay both the winner and the loser. There must be a single decision,
	// revision, publication refresh and (only on acceptance) booking task.
	svc = roster.Service{DB: pool, Access: svc.Access}
	if _, err := svc.AnswerOffer(ctx, accept); err != a {
		t.Fatalf("replayed answer: %v", err)
	}
	if _, err := svc.PassOffer(ctx, pass); err != p {
		t.Fatalf("replayed pass: %v", err)
	}
	var ok bool
	err := pool.QueryRow(ctx, `
		SELECT g.roster_version=5 AND t.schedule_revision=5
			AND (SELECT count(*) FROM audit_log WHERE entity_id=g.id AND changes->>'offerId'=$2)=1
			AND (SELECT count(*) FROM delivery_job WHERE game_id=g.id AND kind='REFRESH_PIN')=5
			AND (SELECT count(*) FROM captain_task WHERE game_id=g.id AND status='OPEN' AND kind='BOOK_NOW')=$3::bool::int
			AND (SELECT count(*) FROM delivery_job WHERE game_id=g.id AND kind='PROMOTED')=$3::bool::int
			AND (SELECT count(*) FROM delivery_job WHERE kind='SEAT_OFFER' AND payload->>'registrationId'=$4::uuid::text)=2
			AND (SELECT status='SUPERSEDED' AND attempts=0 FROM delivery_job WHERE dedupe_key='seat-offer:'||$2)
			AND NOT EXISTS (SELECT FROM delivery_job WHERE team_id<>g.team_id)
			AND NOT EXISTS (SELECT FROM delivery_job WHERE kind='PROMOTED' AND payload->>'offerId'<>$6)
			AND (SELECT seat_offer_id IS NULL AND status=CASE WHEN $3 THEN 'MAIN' ELSE 'LEFT' END FROM registration WHERE id=$4)
			AND (SELECT status='WAITLIST' AND (seat_offer_id IS NULL)=$3 AND seat_offer_id IS DISTINCT FROM $2::text::uuid FROM registration WHERE id=$5)
		FROM game g JOIN team t ON t.id=g.team_id WHERE g.id=$1`, id, held, a == nil, head, next, button).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("inconsistent decision: accept=%v pass=%v err=%v", a, p, err)
	}
}

func TestOfferDeclineLeaveAndAccept(t *testing.T) {
	pool, svc := database(t)
	ctx := t.Context()
	id := game(t, pool, 1)
	exec(t, pool, "UPDATE game SET starts_at=clock_timestamp()+interval '1 hour' WHERE id=$1", id)
	signup := func(user string) string {
		return join(t, svc, roster.JoinCommand{Command: command(id, user)}).Registration.ID
	}
	main, head, next := signup(testutil.Dima), signup(julia), signup(peter)
	leave(t, svc, roster.LeaveCommand{Command: command(id, testutil.Dima), RegistrationID: main, Reason: "OTHER"})
	offer := offers(t, pool, id)[head]
	// Silence, even past reminders, must not release a seat on restart.
	exec(t, pool, "UPDATE registration SET seat_offered_at=clock_timestamp()-interval '12 hours' WHERE id=$1", head)
	svc = roster.Service{DB: pool, Access: svc.Access}
	last := signup(testutil.Dima)
	if held := offers(t, pool, id); len(held) != 1 || held[head] != offer {
		t.Fatalf("lost hold: %v", held)
	}
	decline := answer(id, julia, offer, "DECLINE")
	left, err := svc.AnswerOffer(ctx, decline)
	if err != nil || left.Registration.ID != head || left.Registration.Status != "LEFT" || left.Roster.WaitingCount != 2 {
		t.Fatalf("decline: %+v %v", left, err)
	}
	second := offers(t, pool, id)[next]
	if second == "" || second == offer {
		t.Fatal("decline did not advance to the next waiter")
	}
	leave(t, svc, roster.LeaveCommand{Command: command(id, peter), RegistrationID: next})
	if _, err := svc.AnswerOffer(ctx, answer(id, peter, second, "ACCEPT")); !errors.Is(err, roster.ErrStaleOffer) {
		t.Fatalf("late answer after exit: %v", err)
	}
	third := offers(t, pool, id)[last]
	if _, err := svc.PassOffer(ctx, roster.OfferCommand{Command: command(id, testutil.Dima), OfferID: third}); err != nil {
		t.Fatal(err)
	}
	if r := join(t, svc, roster.JoinCommand{Command: command(id, peter)}); r.Registration.Status != "MAIN" || r.Roster.WaitingCount != 0 {
		t.Fatalf("empty queue: %+v", r)
	} else {
		main = r.Registration.ID
	}
	rejoined := signup(julia)
	leave(t, svc, roster.LeaveCommand{Command: command(id, testutil.Dima), RegistrationID: main, Reason: "OTHER"})
	current := offers(t, pool, id)[rejoined]
	if _, err := svc.AnswerOffer(ctx, answer(id, julia, offer, "ACCEPT")); !errors.Is(err, roster.ErrStaleOffer) {
		t.Fatalf("old offer after rejoining: %v", err)
	}
	accept := answer(id, julia, current, "ACCEPT")
	exec(t, pool, "ALTER TABLE delivery_job ADD CONSTRAINT stop_refresh CHECK (kind <> 'REFRESH_PIN') NOT VALID")
	if _, err := svc.AnswerOffer(ctx, accept); err == nil || offers(t, pool, id)[rejoined] != current {
		t.Fatalf("partial acceptance: %v", err)
	}
	exec(t, pool, "ALTER TABLE delivery_job DROP CONSTRAINT stop_refresh")
	got, err := svc.AnswerOffer(ctx, accept)
	if err != nil || got.Registration.ID != rejoined || got.Registration.Status != "MAIN" ||
		got.Roster.MainCount != 1 || got.Roster.WaitingCount != 0 {
		t.Fatalf("accept: %+v %v", got, err)
	}
	if replay, err := svc.AnswerOffer(ctx, accept); err != nil || !reflect.DeepEqual(got, replay) {
		t.Fatalf("accept replay: %+v %v", replay, err)
	}
	if _, err := svc.Leave(ctx, roster.LeaveCommand{Command: command(id, julia), RegistrationID: rejoined}); !errors.Is(err, roster.ErrLeaveRequiresCaptain) {
		t.Fatalf("accepted seat not protected in last hour: %v", err)
	}
}

func TestGuestOfferAfterCaptainDeparture(t *testing.T) {
	pool, svc := database(t)
	ctx := t.Context()
	id := game(t, pool, 2)
	exec(t, pool, "UPDATE game SET starts_at=clock_timestamp()+interval '3 hours' WHERE id=$1", id)
	captain := join(t, svc, roster.JoinCommand{Command: command(id, testutil.Dima)})
	join(t, svc, roster.JoinCommand{Command: command(id, peter)})
	guest := join(t, svc, roster.JoinCommand{Command: command(id, testutil.Dima), Add: &roster.Addition{GuestName: "Саша"}})
	leave(t, svc, roster.LeaveCommand{Command: command(id, testutil.Dima), RegistrationID: captain.Registration.ID})

	// Leaving the lineup alone keeps the captain and the right to answer.
	offer := offers(t, pool, id)[guest.Registration.ID]
	check := func(user string) {
		t.Helper()
		items, err := svc.SeatOffers(ctx, command(id, user))
		if err != nil || len(items) != 1 || items[0].OfferID != offer || !items[0].CanAccept ||
			items[0].ResponsibleID == nil || *items[0].ResponsibleID != member(t, pool, testutil.North, user) {
			t.Fatalf("guest offer: %+v %v", items, err)
		}
	}
	check(testutil.Dima)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return teams.Depart(ctx, tx, -1000000000001, testutil.DimaTelegram, time.Now().Unix())
	}); err != nil {
		t.Fatal(err)
	}
	check(peter)
	if _, err := svc.AnswerOffer(ctx, answer(id, testutil.Dima, offer, "ACCEPT")); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("former captain could answer: %v", err)
	}
	if _, err := svc.AnswerOffer(ctx, answer(id, peter, offer, "ACCEPT")); err != nil {
		t.Fatal(err)
	}
}

func TestGuestOffersFollowCaptain(t *testing.T) {
	pool, svc := database(t)
	ctx := t.Context()
	id := game(t, pool, 1)
	juliaID := member(t, pool, testutil.North, julia)
	peterID := member(t, pool, testutil.North, peter)
	exec(t, pool, "UPDATE game SET starts_at=clock_timestamp()+interval '45 minutes' WHERE id=$1", id)
	join(t, svc, roster.JoinCommand{Command: command(id, testutil.Dima)})
	guest := func(inviter string) string {
		return join(t, svc, roster.JoinCommand{Command: command(id, testutil.Dima),
			Add: &roster.Addition{GuestName: "Саша", InvitedBy: inviter}}).Registration.ID
	}
	a, b := guest(juliaID), guest("")
	if _, err := svc.ChangeLimits(ctx, roster.LimitsCommand{Command: command(id, testutil.Dima), Capacity: 3, ExpectedVersion: 1, WaitlistEnabled: true}); err != nil {
		t.Fatal(err)
	}
	held := offers(t, pool, id)
	exec(t, pool, "UPDATE game SET captain_id=$2 WHERE id=$1", id, peterID)
	items, err := svc.SeatOffers(ctx, command(id, peter))
	if err != nil || len(items) != 2 || items[0].RegistrationID != a || *items[0].ResponsibleID != juliaID ||
		items[0].CanRespond || !items[0].CanPass || items[1].RegistrationID != b || *items[1].ResponsibleID != peterID ||
		!items[1].CanAccept || *items[0].GuestName != *items[1].GuestName {
		t.Fatalf("guest offers: %+v %v", items, err)
	}
	for _, cmd := range []roster.AnswerCommand{answer(id, testutil.Dima, held[b], "ACCEPT"),
		answer(id, peter, held[a], "DECLINE"), answer(id, julia, held[b], "ACCEPT")} {
		if _, err := svc.AnswerOffer(ctx, cmd); !errors.Is(err, teams.ErrRoleRequired) {
			t.Fatalf("wrong guest or former captain: %v", err)
		}
	}
	// A temporary booking pause and a smaller venue limit must neither
	// discard the offers nor let the second guest bypass the first.
	accept := func(user, target string) error {
		_, err := svc.AnswerOffer(ctx, answer(id, user, held[target], "ACCEPT"))
		return err
	}
	exec(t, pool, "UPDATE game SET booking_status='DECLINED' WHERE id=$1", id)
	if err := accept(julia, a); !errors.Is(err, roster.ErrClosed) {
		t.Fatalf("promotion during pause: %v", err)
	}
	exec(t, pool, "UPDATE game SET booking_status='CONFIRMED',confirmed_seats=2 WHERE id=$1", id)
	if err := accept(peter, b); !errors.Is(err, roster.ErrClosed) {
		t.Fatalf("earlier guest bypassed: %v", err)
	}
	exec(t, pool, "UPDATE game SET confirmed_seats=3 WHERE id=$1", id)
	if err := accept(peter, b); err != nil || !reflect.DeepEqual(offers(t, pool, id), map[string]string{a: held[a]}) {
		t.Fatalf("independent acceptance: %v", err)
	}
	if err := accept(julia, a); err != nil || len(offers(t, pool, id)) != 0 {
		t.Fatalf("inviter acceptance: %v", err)
	}
}
