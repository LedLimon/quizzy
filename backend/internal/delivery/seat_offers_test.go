package delivery

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
	"github.com/LedLimon/quizzy/backend/migrations"
)

func TestSeatOfferUpgradeAndLostReply(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 37); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	f := fixture{pool: pool, a: testutil.North}
	f.exec(t, `
		INSERT INTO game(team_id,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,reminders,status)
		SELECT id,'Квиз',now()+delta,'UTC','{}',1,1,true,'{}','PUBLISHED'
		FROM team CROSS JOIN (VALUES (interval '1 hour'),(interval '-1 hour')) v(delta) WHERE public_key='north';
		INSERT INTO registration(team_id,game_id,member_id,added_by,status,queue_seq,seat_offer_id,seat_offered_at)
		SELECT g.team_id,g.id,m.id,m.id,'WAITLIST',1,gen_random_uuid(),now()
		FROM game g JOIN team_member m ON m.team_id=g.team_id WHERE m.display_name='Юля'`)
	if _, err := provider.UpTo(ctx, 41); err != nil {
		t.Fatal(err)
	}
	// A pre-upgrade send reached the old group. Only the live hold needs
	// a replacement, preserving the original ID used by the Mini App.
	f.exec(t, `WITH sent AS (
		UPDATE delivery_job j SET status='SENT',attempts=1,message_id=71,
			payload=payload||jsonb_build_object('memberId',m.member_id)
		FROM registration_responsible m WHERE j.payload->>'registrationId'=m.registration_id::text
		RETURNING j.id
	) INSERT INTO delivery_attempt(job_id,attempt,chat_id) SELECT id,1,-100 FROM sent`)
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var key string
	if err := pool.QueryRow(ctx, `SELECT 'seat-offer:'||r.seat_offer_id FROM registration r
		JOIN game g ON g.id=r.game_id JOIN seat_offer_message p ON p.dedupe_key='seat-offer:'||r.original_offer_id
		WHERE g.starts_at>now() AND r.seat_offer_id<>r.original_offer_id AND p.chat_id=-100`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	f.check(t, key, "PENDING", 0)
	sender := NotificationSender{Offer: func(_ context.Context, chat int64, m OfferMessage) (int64, error) {
		if chat != -1000000000001 || m.MessageID != 0 || !strings.Contains(m.Text, "tg://user?id=5000000007") ||
			"seat-offer:"+m.OfferID != key {
			t.Fatal("wrong offer", chat, m)
		}
		return 0, context.DeadlineExceeded
	}}
	step(t, sender.Worker(pool), true)
	f.check(t, key, "UNKNOWN", 1)
	step(t, sender.Worker(pool), false)
}
