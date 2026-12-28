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
	t.Run("before membership history", func(t *testing.T) { testUpgradeAssignments(t, 13) })
	t.Run("with membership history", func(t *testing.T) { testUpgradeAssignments(t, 17) })
}

func testUpgradeAssignments(t *testing.T, schema int64) {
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
	if _, err := provider.UpTo(ctx, schema); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	f := fixture{pool: pool}
	if schema == 13 {
		// In main both a departure followed by login and two role edits
		// increment version twice. Only role edits leave an audit trail.
		f.exec(t, `
			UPDATE team_member SET created_at='2026-01-01', verified_at='2026-01-03',
				updated_at='2026-01-03', version=3, role='PLAYER' WHERE user_id=$1`, testutil.Dima)
		f.exec(t, `
			INSERT INTO audit_log(team_id, actor_id, action, entity_type, entity_id, changes, created_at)
			SELECT team_id, user_id, 'ROLE_CHANGED', 'team_member', id,
				jsonb_build_object('role', r, 'version', v), '2026-01-03'
			FROM team_member CROSS JOIN (VALUES ('CAPTAIN', 2), ('PLAYER', 3)) AS edits(r,v)
			WHERE id=$1`, bridgesDima)
	} else {
		f.exec(t, `
			UPDATE team_member SET created_at='2026-01-01', joined_at='2026-01-03',
				member_event_at='2026-01-02', member_update_id=15, role='PLAYER' WHERE id=$1`, northDima)
		f.exec(t, `
			UPDATE team_member SET created_at='2026-01-01', joined_at='2026-01-01',
				active=false, verified_at='2026-01-03', updated_at='2026-01-03' WHERE id=$1`, bridgesDima)
	}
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
	if schema == 17 {
		f.exec(t, "UPDATE team_member SET active=true, joined_at='2026-01-05' WHERE id=$1", bridgesDima)
	}
	got := f.scalar(t, `
		SELECT coalesce(string_agg(g.title, ',' ORDER BY g.title), '') FROM game g
		JOIN team_member m ON m.id=g.captain_id WHERE m.id=$1 AND current_captain(g, m)`, northDima)
	if got != "transfer" {
		t.Fatalf("only the explicit post-return transfer should survive, got %q", got)
	}
	other := f.scalar(t, `SELECT count(*)::text FROM game g JOIN team_member m ON m.id=g.captain_id
		WHERE m.id=$1 AND current_captain(g,m)`, bridgesDima)
	if schema == 13 && other != "2" || schema == 17 && other != "0" {
		t.Fatalf("unexpected other team assignments after upgrade from %d: %s", schema, other)
	}
}
