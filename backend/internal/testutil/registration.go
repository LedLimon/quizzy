package testutil

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/storage"
)

// RegistrationGame provides the same last seat and delivered pin to both
// transports. Allow automatic promotion and finish before the 48h results check.
func RegistrationGame(t testing.TB) (*pgxpool.Pool, string) {
	t.Helper()
	ctx := t.Context()
	pool, err := storage.Open(ctx, Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	TwoTeams(t, pool)
	var id string
	err = pool.QueryRow(ctx, `
		WITH sent AS (
			INSERT INTO delivery_job(team_id,kind,dedupe_key,status,attempts,message_id)
			SELECT id,'REFRESH_PIN','pin:'||id,'SENT',1,42 FROM team RETURNING id,team_id
		), attempts AS (
			INSERT INTO delivery_attempt(job_id,attempt,chat_id)
			SELECT s.id,1,t.chat_id FROM sent s JOIN team t ON t.id=s.team_id
		)
		INSERT INTO game(team_id,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,reminders,status)
		VALUES ($1,'Квиз',now()+interval '25 hours','Europe/Moscow','{}',1,1,true,'{}','PUBLISHED')
		RETURNING id`, North).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return pool, id
}
