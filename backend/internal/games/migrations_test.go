package games_test

import (
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
	"github.com/LedLimon/quizzy/backend/migrations"
)

func TestGameServiceMigrateExistingDatabase(t *testing.T) {
	t.Run("identity delivery and sessions", func(t *testing.T) {
		testMigrateExistingDatabase(t, false)
	})
	t.Run("shared audit and Telegram already applied", func(t *testing.T) {
		testMigrateExistingDatabase(t, true)
	})
}

// Upgrade the last release with real application rows, not just an empty schema.
func TestUpgradePublishedGame(t *testing.T) {
	ctx := t.Context()
	pool := gameDB(t)
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 13); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	_, err = pool.Exec(ctx, `
		UPDATE team SET migrated_from_chat_id=-42 WHERE public_key='north';
		INSERT INTO game(team_id, title, starts_at, time_zone, details, min_to_book,
			capacity, waitlist_enabled, reminders, status)
		SELECT id, 'Игра', now() + interval '1 day', time_zone,
			'{"format":"OFFLINE","address":"Невский проспект, 10"}', 2, 6, true, '{}', 'PUBLISHED'
		FROM team WHERE public_key='north';
		INSERT INTO game(team_id, title, starts_at, time_zone, details, min_to_book,
			capacity, waitlist_enabled, reminders, status)
		SELECT id, 'Черновик', now() + interval '1 day', time_zone,
			'{"format":"OFFLINE","address":"Санкт-Петербург, Невский проспект, 10"}', 2, 6, true, '{}', 'DRAFT'
		FROM team WHERE public_key='bridges';
		-- The previous schema never stored a venue city. Defaults may have
		-- changed even when the game and team still have the same time zone.
		UPDATE team SET city='Екатеринбург', time_zone='Asia/Yekaterinburg', version=version+1
		WHERE public_key='north';
		UPDATE team SET city='Москва', version=version+1 WHERE public_key='bridges';
		INSERT INTO delivery_job(team_id, kind, dedupe_key, status, last_error, attempts)
		SELECT id, 'REFRESH_PIN', 'legacy-pin', 'UNKNOWN', 'timeout', 1 FROM team WHERE public_key='north'`)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := storage.Migrate(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	var ok bool
	err = pool.QueryRow(ctx, `
		SELECT g.city IS NULL AND g.time_zone='Europe/Moscow'
			AND g.details->>'address'='Невский проспект, 10'
			AND EXISTS (SELECT FROM game WHERE team_id=$3 AND city IS NULL AND status='DRAFT'
				AND details->>'address'='Санкт-Петербург, Невский проспект, 10')
			AND g.status = 'PUBLISHED' AND m.role = 'CAPTAIN'
			AND m.role_granted_at IS NOT NULL AND j.status = 'UNKNOWN' AND j.attempts = 1
		FROM team t JOIN game g ON g.team_id = t.id
		JOIN telegram_chat_migration h ON h.new_chat_id = t.chat_id AND h.old_chat_id = -42
		JOIN team_member m ON m.team_id = t.id AND m.user_id = $1
		JOIN delivery_job j ON j.team_id = t.id AND j.dedupe_key = 'legacy-pin'
		WHERE t.id = $2`, testutil.Dima, testutil.North, testutil.Bridges).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("migration lost game, role, chat or unresolved delivery: %v", err)
	}
}

func TestRetireSeatConflict(t *testing.T) {
	ctx := t.Context()
	pool := gameDB(t)
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 35); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	_, err = pool.Exec(ctx, `
		INSERT INTO game(team_id,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,
			reminders,status,booking_status,confirmed_seats,next_seq)
		SELECT id,'Игра',now()+interval '2 days',time_zone,'{}',4,8,true,'{}','PUBLISHED','CONFIRMED',6,9
		FROM team WHERE public_key='north';
		INSERT INTO registration(team_id,game_id,added_by,guest_name,status,queue_seq)
		SELECT g.team_id,g.id,m.id,'Гость '||n,CASE WHEN n<=7 THEN 'MAIN' ELSE 'WAITLIST' END,n
		FROM game g JOIN team_member m ON m.team_id=g.team_id AND m.role='ADMIN'
		CROSS JOIN generate_series(1,8) n;
		INSERT INTO captain_task(team_id,game_id,kind,reason_key)
		SELECT team_id,id,'SEAT_CONFLICT','conflict' FROM game;
		INSERT INTO delivery_job(team_id,game_id,kind,dedupe_key,status,lease_until)
		SELECT team_id,id,kind,key,status_code,lease FROM game CROSS JOIN (VALUES
			('SEAT_CONFLICT','conflict','PENDING',NULL),
			('SEAT_REMOVED','removed','LEASED',now()+interval '1 minute'),
			('SEAT_CONFLICT','past','SENT',NULL),
			('REMINDER','next','PENDING',NULL)
		) jobs(kind,key,status_code,lease)`)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = pool.QueryRow(ctx, `
		SELECT (SELECT status='DISMISSED' AND version=2 FROM captain_task WHERE reason_key='conflict')
			AND (SELECT count(*)=2 FROM delivery_job WHERE dedupe_key IN ('conflict','removed')
				AND status='SUPERSEDED' AND lease_until IS NULL)
			AND (SELECT status='SENT' FROM delivery_job WHERE dedupe_key='past')
			AND (SELECT status='PENDING' FROM delivery_job WHERE dedupe_key='next')
			AND (SELECT confirmed_seats=6 AND capacity=8 FROM game)
			AND (SELECT count(*)=7 FROM registration WHERE status='MAIN')
			AND (SELECT queue_seq=8 FROM registration WHERE status='WAITLIST')`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("unexpected tasks, deliveries or lineup after upgrade: %v", err)
	}
}

func testMigrateExistingDatabase(t *testing.T, withTelegram bool) {
	t.Helper()
	ctx := t.Context()
	pool := gameDB(t)
	legacy := fstest.MapFS{}
	legacyFiles := []string{"00001_identity.sql", "00004_delivery.sql", "00006_sessions.sql"}
	if withTelegram {
		legacyFiles = append(legacyFiles, "00007_audit_log.sql", "00008_telegram.sql")
	}
	for _, name := range legacyFiles {
		data, err := fs.ReadFile(migrations.Files, name)
		if err != nil {
			t.Fatal(err)
		}
		legacy[name] = &fstest.MapFile{Data: data}
	}
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, legacy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	legacyGameID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO delivery_job(team_id, game_id, kind, dedupe_key, status, message_id)
		VALUES ($1, $2, 'LEGACY', 'legacy', 'SENT', 42)`, testutil.North, legacyGameID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO app_session(token_hash, user_id, login_key, expires_at)
		VALUES ('legacy'::bytea, $1, gen_random_uuid(), now() + interval '1 hour')`, testutil.Dima); err != nil {
		t.Fatal(err)
	}
	if withTelegram {
		if _, err := pool.Exec(ctx, `
			INSERT INTO audit_log(team_id, actor_id, action, entity_type, entity_id, changes)
			VALUES ($1, $2, 'SETUP', 'TEAM', $1, '{}')`, testutil.North, testutil.Dima); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO telegram_inbox(update_id, kind, payload)
			VALUES (42, 'SETUP', '{}')`); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := storage.Migrate(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	var oldGameID, userID string
	var messageID, versionsBeforeGames int
	err = pool.QueryRow(ctx, `
		SELECT d.game_id, d.message_id, s.user_id, (
			SELECT count(*) FROM goose_db_version
			WHERE is_applied AND version_id > 0
			AND id < (SELECT id FROM goose_db_version WHERE version_id = 2 AND is_applied)
		)
		FROM delivery_job d CROSS JOIN app_session s WHERE d.dedupe_key = 'legacy'`).
		Scan(&oldGameID, &messageID, &userID, &versionsBeforeGames)
	if err != nil || oldGameID != legacyGameID || messageID != 42 || userID != testutil.Dima ||
		versionsBeforeGames != len(legacyFiles) {
		t.Fatalf("migration changed existing data or history: %q, %d, %q, %d, %v",
			oldGameID, messageID, userID, versionsBeforeGames, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE delivery_job SET updated_at = now() WHERE dedupe_key = 'legacy'"); err != nil {
		t.Fatalf("migration prevented updating an existing delivery row: %v", err)
	}
	if withTelegram {
		var auditAction, inboxKind string
		err := pool.QueryRow(ctx, `
			SELECT a.action, i.kind FROM audit_log a CROSS JOIN telegram_inbox i
			WHERE a.team_id = $1 AND i.update_id = 42`, testutil.North).Scan(&auditAction, &inboxKind)
		if err != nil || auditAction != "SETUP" || inboxKind != "SETUP" {
			t.Fatalf("migration changed existing audit or Telegram data: %q, %q, %v", auditAction, inboxKind, err)
		}
	}
	draft := createGame(t, gameService(t, pool), command(draftBody))
	const insertJob = "INSERT INTO delivery_job(team_id, game_id, kind, dedupe_key) VALUES ($1, $2, 'JOB', $3)"
	if _, err := pool.Exec(ctx, insertJob, testutil.North, draft.Game.ID, "same-team"); err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, insertJob, testutil.Bridges, draft.Game.ID, "wrong-team")
	requireForeignKey(t, err, "delivery_job_team_game_fk")

	_, err = pool.Exec(ctx, `
		INSERT INTO captain_task(team_id, game_id, kind, reason_key)
		VALUES ($1, $2, 'BOOK_NOW', 'wrong-team')`, testutil.Bridges, draft.Game.ID)
	requireForeignKey(t, err, "captain_task_team_id_game_id_fkey")

	foreignCaptain := memberID(t, pool, testutil.Bridges, testutil.Eva)
	_, err = pool.Exec(ctx, "UPDATE game SET captain_id = $1 WHERE id = $2", foreignCaptain, draft.Game.ID)
	requireForeignKey(t, err, "game_team_id_captain_id_fkey")
}

func requireForeignKey(t *testing.T, err error, constraint string) {
	t.Helper()
	var dbErr *pgconn.PgError
	if !errors.As(err, &dbErr) || dbErr.Code != "23503" || dbErr.ConstraintName != constraint {
		t.Fatalf("expected violation of %s, got %v", constraint, err)
	}
}
