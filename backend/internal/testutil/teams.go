package testutil

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	North              = "00000000-0000-4000-8000-000000000001"
	Bridges            = "00000000-0000-4000-8000-000000000002"
	Dima               = "00000000-0000-4000-8000-000000000003"
	Eva                = "00000000-0000-4000-8000-000000000004"
	DimaTelegram int64 = 5000000003
)

// TwoTeams follows MVP §12.1. The IDs of Dima and his memberships also match
// the shared /me example, so the HTTP test can compare the entire response.
func TwoTeams(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(t.Context(), `
		INSERT INTO team(id, name, chat_id, public_key) VALUES
			('00000000-0000-4000-8000-000000000001', 'Север', -1000000000001, 'north'),
			('00000000-0000-4000-8000-000000000002', 'Мосты', -1000000000002, 'bridges');
		WITH roster(team, n, name, role) AS (
			VALUES ('north', 5, 'Гера', 'ADMIN'), ('north', 3, 'Дима', 'CAPTAIN'),
				('north', 7, 'Юля', 'PLAYER'), ('north', 8, 'Петя', 'PLAYER'),
				('bridges', 4, 'Ева', 'ADMIN'), ('bridges', 6, 'Таня', 'CAPTAIN'),
				('bridges', 3, 'Дима', 'PLAYER'), ('bridges', 9, 'Рома', 'PLAYER')
			UNION ALL SELECT 'north', n, 'Игрок ' || n, 'PLAYER' FROM generate_series(10,17) n
			UNION ALL SELECT 'bridges', n, 'Игрок ' || n, 'PLAYER' FROM generate_series(18,23) n
		), users AS (
			INSERT INTO app_user(id, telegram_user_id, name)
			SELECT DISTINCT ('00000000-0000-4000-8000-' || lpad(n::text,12,'0'))::uuid, 5000000000+n, name
			FROM roster RETURNING id, telegram_user_id
		)
		INSERT INTO team_member(id, team_id, user_id, display_name, role, verified_at)
		SELECT CASE WHEN r.n <> 3 THEN gen_random_uuid()
			WHEN r.team = 'north' THEN '00000000-0000-4000-8000-000000000021'::uuid
			ELSE '00000000-0000-4000-8000-000000000022'::uuid END,
			t.id, u.id, r.name, r.role, '2026-01-05 10:00:00+03'
		FROM roster r JOIN users u ON u.telegram_user_id = 5000000000+r.n
		JOIN team t ON t.public_key = r.team`)
	if err != nil {
		t.Fatal(err)
	}
}

// SetupInviter seeds the private /start and bot addition preceding a manual setup.
func SetupInviter(t testing.TB, pool *pgxpool.Pool, actor int64, groups ...int64) {
	t.Helper()
	_, err := pool.Exec(t.Context(), `INSERT INTO app_user(telegram_user_id,name,can_dm)
		VALUES ($1,'Администратор',true) ON CONFLICT(telegram_user_id) DO UPDATE SET can_dm=true`, actor)
	if err != nil {
		t.Fatal(err)
	}
	for _, group := range groups {
		if _, err := pool.Exec(t.Context(), `INSERT INTO telegram_unbound_bot(chat_id,event_time,update_id,can_deliver,can_send,inviter_id)
			VALUES ($1,1,0,true,true,$2)`, group, actor); err != nil {
			t.Fatal(err)
		}
	}
}
