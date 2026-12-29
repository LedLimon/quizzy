package games_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
	"github.com/LedLimon/quizzy/backend/migrations"
)

func TestUpgradePrebookingCheck(t *testing.T) {
	ctx := t.Context()
	pool := gameDB(t)
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 33); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	s := gameFixture{}
	s.Pool = pool
	execGameSQL(t, s, `
		INSERT INTO game(team_id,title,starts_at,time_zone,details,min_to_book,capacity,
			waitlist_enabled,reminders,status,booking_status,prebooked)
		SELECT id,v.name,now()+delta,time_zone,'{}',4,8,true,'{}','PUBLISHED','CONFIRMED',true
		FROM team CROSS JOIN (VALUES ('early',interval '48 hours'), ('late',interval '12 hours'),
			('checked',interval '12 hours')) v(name,delta) WHERE public_key='north';
		INSERT INTO captain_task(team_id,game_id,kind,reason_key)
		SELECT team_id,id,'LOW_ROSTER','early-warning' FROM game WHERE title='early';
		INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key)
		SELECT team_id,game_id,kind,reason_key FROM captain_task;
		INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,payload,run_at,status)
		SELECT team_id,id,'BOOKING_CHECK','BOOKING_CHECK:'||id||':1:dayBefore',
			'{"ruleId":"dayBefore","timingVersion":1}',starts_at-interval '24 hours','SENT'
		FROM game WHERE title='checked'`)
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	checkLifecycle(t, s, `SELECT bool_and(prebooked AND prebooking_checked=(title='checked')) FROM game`)
	checkLifecycle(t, s, `SELECT c.status='DISMISSED' AND j.status='SUPERSEDED'
		FROM captain_task c JOIN delivery_job j ON j.dedupe_key=c.reason_key WHERE c.reason_key='early-warning'`)
	checkLifecycle(t, s, `SELECT count(*)=1 AND bool_and(g.title='late' AND j.run_at<=now())
		FROM delivery_job j JOIN game g ON g.id=j.game_id WHERE j.kind='BOOKING_CHECK' AND j.status='PENDING'`)
}
