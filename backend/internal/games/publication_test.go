package games_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/storage"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
	"github.com/LedLimon/quizzy/backend/migrations"
)

func TestPublicationUpgrade(t *testing.T) {
	ctx := t.Context()
	pool := gameDB(t)
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 29); err != nil {
		t.Fatal(err)
	}
	testutil.TwoTeams(t, pool)
	s := gameService(t, pool)
	// Seed schema 29 directly. The current draft API also reads newer columns.
	legacyDraft := func() string {
		t.Helper()
		var id string
		err := pool.QueryRow(ctx, `INSERT INTO game(team_id,captain_id,title,starts_at,time_zone,details,
			min_to_book,capacity,waitlist_enabled,reminders)
			SELECT team_id,id,'Кино','2027-01-01 00:30:00+03','Europe/Moscow',
				'{"format":"ONLINE","instructions":"В чате","price":{"unit":"UNKNOWN"}}',4,6,true,'{}'
			FROM team_member WHERE team_id=$1 AND user_id=$2 RETURNING id`, testutil.North, testutil.Dima).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	old, archive, draft := legacyDraft(), legacyDraft(), legacyDraft()
	for _, id := range []string{old, archive} {
		execGameSQL(t, s, "UPDATE game SET status='PUBLISHED' WHERE id=$1", id)
		seedLineup(t, s, id)
	}
	execGameSQL(t, s, `UPDATE game SET status='FINISHED',archived_at=now(),roster_frozen_at=now(),
		roster_snapshot='{"history":"unchanged"}' WHERE id=$1`, archive)
	execGameSQL(t, s, `UPDATE team SET schedule_revision=12 WHERE id=$1`, testutil.North)
	execGameSQL(t, s, `WITH sent AS (
		INSERT INTO delivery_job(team_id,kind,dedupe_key,payload,status,attempts,message_id,pin_hash)
		VALUES ($1,'REFRESH_PIN','old','{"revision":12}','SENT',1,53,'hash') RETURNING id,team_id)
		INSERT INTO delivery_attempt(job_id,attempt,chat_id) SELECT s.id,1,t.chat_id FROM sent s JOIN team t ON t.id=s.team_id`, testutil.North)
	history := func() string {
		t.Helper()
		var result string
		// New nullable fields must not change the snapshot unless populated.
		if err := pool.QueryRow(ctx, `SELECT jsonb_agg(jsonb_strip_nulls(to_jsonb(r)) ORDER BY r.id)::text
			FROM registration r`).Scan(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := history()
	for range 2 {
		if err := storage.Migrate(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	worker := delivery.Worker{Pool: pool, Kind: "REFRESH_PIN"}
	if err := worker.Refresh(ctx, ""); err != nil {
		t.Fatal(err)
	}
	checkLifecycle(t, s, `SELECT count(*)=1 AND bool_and(p.status='DELIVERED' AND p.chat_id=t.chat_id
		AND p.message_id=53 AND p.content_hash='hash' AND p.rendered_revision=12)
		AND (SELECT count(*) FROM delivery_job)=1
		AND (SELECT count(*) FROM game WHERE publication_id IS NOT NULL)=2
		AND (SELECT publication_id IS NULL FROM game WHERE id=$1)
		AND (SELECT roster_snapshot->>'history'='unchanged' FROM game WHERE id=$2)
		FROM publication_delivery p JOIN team t ON t.id=p.team_id`, draft, archive)
	if _, err := pool.Exec(ctx, "UPDATE game SET title='changed' WHERE id=$1", archive); err == nil {
		t.Fatal("archive protection lost")
	}
	ids := []string{draft, createGame(t, s, command(draftBody)).Game.ID, createGame(t, s, command(draftBody)).Game.ID}
	p := preview(t, s, ids...)
	if len(p.Games) != 3 || strings.Contains(p.PinText, "Юля") {
		t.Fatalf("old lineup in preview: %s", p.PinText)
	}
	cmd := confirm(p, ids...)
	execGameSQL(t, s, `ALTER TABLE delivery_job ADD CONSTRAINT stop_send CHECK (kind<>'REFRESH_PIN') NOT VALID`)
	if _, err := s.Publish(ctx, testutil.North, s.dima, cmd); err == nil {
		t.Fatal("queue failure expected")
	}
	checkLifecycle(t, s, `SELECT (SELECT count(*) FROM publication)=1
		AND (SELECT count(*) FROM game WHERE status='DRAFT' AND publication_id IS NULL)=3
		AND (SELECT count(*) FROM delivery_job)=1
		AND NOT EXISTS(SELECT FROM command_result WHERE operation='publishSchedule')
		AND NOT EXISTS(SELECT FROM audit_log WHERE action='GAME_PUBLISHED')`)
	execGameSQL(t, s, "ALTER TABLE delivery_job DROP CONSTRAINT stop_send")
	pub := publish(t, s, cmd)
	if pub.ID == "" || len(pub.GameIDs) != 3 || !reflect.DeepEqual(pub, publish(t, s, cmd)) {
		t.Fatalf("replay: %+v", pub)
	}
	if err := worker.Refresh(ctx, ""); err != nil {
		t.Fatal(err)
	}
	checkLifecycle(t, s, `SELECT (SELECT count(*) FROM publication)=2
		AND (SELECT count(*) FROM game WHERE publication_id=$1 AND id=ANY($2::uuid[]))=3
		AND (SELECT count(*) FROM delivery_job WHERE kind='REFRESH_PIN' AND status='PENDING')=1
		AND EXISTS(SELECT FROM delivery_job WHERE kind='REFRESH_PIN' AND publication_id=$1 AND status='PENDING')
		AND EXISTS(SELECT FROM publication WHERE id<>$1 AND message_id=53 AND revision=12)`, pub.ID, ids)
	if history() != before {
		t.Fatal("registrations changed during migration, rollback or publication")
	}
	_, err = pool.Exec(ctx, `INSERT INTO delivery_job(team_id,publication_id,kind,dedupe_key)
		VALUES ($1,$2,'REFRESH_PIN','foreign')`, testutil.Bridges, pub.ID)
	requireForeignKey(t, err, "delivery_job_team_id_publication_id_fkey")
	if _, err := s.RepairPublication(ctx, testutil.Bridges, pub.ID, s.eva, games.Command{Key: cmd.Key}); !errors.Is(err, teams.ErrNotFound) {
		t.Fatalf("foreign repair: %v", err)
	}
	if _, err := s.ListPublications(ctx, testutil.North, s.julia); !errors.Is(err, teams.ErrRoleRequired) {
		t.Fatalf("player: %v", err)
	}

	// A restarted worker must not target the old post or rebuild it from the new games.
	s.MiniAppURL = "https://t.me/quizzy_bot/quiz"
	worker.Prepare = func(ctx context.Context, job delivery.Job) (delivery.Request, error) {
		if job.PublicationID == nil || *job.PublicationID != pub.ID || job.PinMessageID != 0 {
			t.Fatalf("misdirected job: %+v", job)
		}
		rendered, err := s.RenderPin(ctx, job.TeamID, job.PublicationID)
		if err != nil || rendered.PreviewText != p.PinText {
			t.Fatalf("message differs from selected games: %s %v", rendered.PreviewText, err)
		}
		return delivery.Request{Send: func(context.Context) (int64, error) { return 54, nil }}, nil
	}
	if ok, err := worker.RunOnce(ctx); err != nil || !ok {
		t.Fatalf("delivery: %v %v", ok, err)
	}
	if ok, err := worker.RunOnce(ctx); err != nil || ok {
		t.Fatalf("unexpected second delivery: %v %v", ok, err)
	}
	checkLifecycle(t, s, `SELECT count(*)=2 AND count(DISTINCT message_id)=2 FROM publication_delivery
		WHERE status='DELIVERED' AND message_id IN (53,54)`)
	if _, err := pool.Exec(ctx, "UPDATE publication SET message_id=53 WHERE id=$1", pub.ID); err == nil {
		t.Fatal("duplicate message address accepted")
	}
	// Replaying a saved legacy response must not re-open the batch.
	execGameSQL(t, s, `UPDATE command_result SET response=response-'publicationId'-'delivery'
		WHERE operation='publishSchedule' AND key=$1`, cmd.Key)
	legacy := publish(t, s, cmd)
	if legacy.ID != "" || legacy.Delivery != nil || !reflect.DeepEqual(legacy.GameIDs, pub.GameIDs) {
		t.Fatalf("legacy response changed: %+v", legacy)
	}
	checkLifecycle(t, s, `SELECT count(*)=2 AND bool_and(status='SENT') FROM delivery_job WHERE kind='REFRESH_PIN'`)
	// With the successful job missing after a restore the saved address
	// still prevents an automatic resend and targets a manual repair.
	execGameSQL(t, s, "DELETE FROM delivery_job WHERE publication_id=$1", pub.ID)
	if err := worker.Refresh(ctx, ""); err != nil {
		t.Fatal(err)
	}
	checkLifecycle(t, s, "SELECT NOT EXISTS(SELECT FROM delivery_job WHERE publication_id=$1)", pub.ID)
	if _, err := s.RepairPublication(ctx, testutil.North, pub.ID, s.dima, games.Command{Key: cmd.Key}); err != nil {
		t.Fatal(err)
	}
	worker.Prepare = func(_ context.Context, job delivery.Job) (delivery.Request, error) {
		if job.PublicationID == nil || *job.PublicationID != pub.ID || job.PinMessageID != 54 {
			t.Fatalf("lost recovered address: %+v", job)
		}
		return delivery.Request{Edit: true, Send: func(context.Context) (int64, error) { return 54, nil }}, nil
	}
	if ok, err := worker.RunOnce(ctx); err != nil || !ok {
		t.Fatalf("restored edit: %v %v", ok, err)
	}
}
