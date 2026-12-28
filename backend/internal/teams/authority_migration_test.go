package teams_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
	"github.com/LedLimon/quizzy/backend/migrations"
)

func TestUpgradeCaptainAssignments(t *testing.T) {
	ctx := t.Context()
	pool, err := storage.Open(ctx, testutil.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 17); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	f := fixture{pool: pool}
	f.exec(t, `
		UPDATE team_member SET created_at='2026-01-01', joined_at='2026-01-03',
			member_event_at='2026-01-02', member_update_id=15, role='PLAYER' WHERE id=$1`, northDima)
	f.exec(t, `
		UPDATE team_member SET created_at='2026-01-01', joined_at='2026-01-01',
			active=false, verified_at='2026-01-03', updated_at='2026-01-03' WHERE id=$1`, bridgesDima)
	f.exec(t, `
		INSERT INTO game(team_id, captain_id, title, starts_at, time_zone, details, min_to_book,
			capacity, waitlist_enabled, reminders, created_at, updated_at)
		SELECT m.team_id, m.id, title, '2026-01-10', 'UTC', '{}', 2, 6, true, '{}', '2026-01-02', '2026-01-04'
		FROM team_member m CROSS JOIN (VALUES ('capacity'), ('transfer')) AS v(title)
		WHERE m.user_id=$1`, testutil.Dima)
	f.exec(t, `
		INSERT INTO audit_log(team_id, actor_id, action, entity_type, entity_id, changes, created_at)
		SELECT team_id, $1, 'GAME_DRAFT_EDITED', 'GAME', id,
			jsonb_build_object('fields', jsonb_build_array(CASE WHEN title='transfer' THEN 'captainId' ELSE 'capacity' END)),
			'2026-01-04'
		FROM game WHERE team_id=$2`, testutil.Dima, testutil.North)
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE team_member SET active=true, joined_at='2026-01-05' WHERE id=$1", bridgesDima)
	got := f.scalar(t, `
		SELECT coalesce(string_agg(g.title, ',' ORDER BY g.title), '') FROM game g
		JOIN team_member m ON m.id=g.captain_id WHERE current_captain(g, m)`)
	if got != "transfer" {
		t.Fatalf("only the explicit post-return transfer should survive, got %q", got)
	}
}
