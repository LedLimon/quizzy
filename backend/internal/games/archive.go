package games

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/teams"
)

// The snapshot supplies MAIN and WAITLIST (including positions). Only a
// personal read needs the registration history, including a final LEFT.
// Limit before pagination so repeated joins never consume extra page slots.
const archiveFields = `g.archived_at, g.cancellation_reason, viewer.role,
	coalesce(current_captain(g, viewer), false),
	CASE WHEN own.status='LEFT' THEN own.id END,
	gr.score::text, gr.place, gr.total_teams, coalesce(gr.version,0), gr.updated_at,
	ARRAY(SELECT a.registration_id::text FROM game_attendance a
		WHERE a.team_id=gr.team_id AND a.game_id=gr.game_id ORDER BY a.registration_id)`

const archiveFrom = `
	FROM game g JOIN team_member viewer ON viewer.team_id=g.team_id AND viewer.id=ANY(@members::uuid[])
	LEFT JOIN game_result gr ON g.status='FINISHED' AND gr.team_id=g.team_id AND gr.game_id=g.id
	LEFT JOIN LATERAL (
		SELECT r.id, r.status FROM registration r
		WHERE @personal AND r.member_id=viewer.id AND r.game_id=g.id
		ORDER BY r.queue_seq DESC LIMIT 1
	) own ON true`

type archiveInfo struct {
	at       *time.Time
	reason   *string
	viewer   teams.Membership
	assigned bool
	leftID   *string
	result   Result
	resultAt *time.Time
}

func (i *archiveInfo) scanFields() []any {
	return []any{&i.at, &i.reason, &i.viewer.Role, &i.assigned, &i.leftID,
		&i.result.Score, &i.result.Place, &i.result.TotalTeams, &i.result.Version, &i.resultAt, &i.result.AttendedRegistrationIDs}
}

func (i archiveInfo) detail(d draft, a actor) (Detail, error) {
	if d.snapshot == nil || d.snapshot.FrozenAt.IsZero() {
		return Detail{}, teams.ErrNotFound
	}
	entry := scheduledGame{draft: d}
	game, _ := entry.scheduleEntry(a, d.snapshot.Lineup, d.snapshot.FrozenAt)
	game.Actions = Actions{}
	game.BookingAtRisk = false
	game.ArchivedAt = utc(i.at)
	game.CancellationReason = i.reason
	game.CanEditResult = game.Status == "FINISHED" && i.viewer.CanEditResult(i.assigned)
	if i.resultAt != nil {
		i.result.UpdatedAt = i.resultAt.UTC()
		game.Result = &i.result
	}
	if i.leftID != nil {
		game.MyRegistration, _ = json.Marshal(map[string]any{"registrationId": *i.leftID, "status": "LEFT", "position": nil})
	}
	return Detail{Game: game, Snapshot: &d.snapshot.Snapshot}, nil
}

func (d draft) archivedDetail(ctx context.Context, tx pgx.Tx, a actor) (Detail, error) {
	var info archiveInfo
	err := tx.QueryRow(ctx, `SELECT `+archiveFields+archiveFrom+`
		WHERE g.team_id=@team AND g.id=@id`, pgx.NamedArgs{
		"members": []string{a.memberID}, "personal": true, "team": d.TeamID, "id": d.ID,
	}).Scan(info.scanFields()...)
	if err != nil {
		return Detail{}, err
	}
	return info.detail(d, a)
}

func readArchive(ctx context.Context, tx pgx.Tx, actors map[string]actor, teamIDs, memberIDs []string, f ScheduleFilter) ([]PersonalGame, error) {
	rows, err := tx.Query(ctx, `
		SELECT g.team_id, g.id, g.status, g.time_zone, g.city, g.note, g.min_to_book, g.waitlist_enabled,
			g.version, g.roster_version, g.roster_snapshot, `+archiveFields+archiveFrom+`
		WHERE g.team_id=ANY(@teams::uuid[]) AND g.status IN ('FINISHED','CANCELLED')
			AND (NOT @personal OR own.id IS NOT NULL)
			AND (@team::uuid IS NULL OR g.team_id=@team)
			AND (@from::timestamptz IS NULL OR g.starts_at >= @from)
			AND (@to::timestamptz IS NULL OR g.starts_at < @to)
			AND (@after::timestamptz IS NULL OR (g.starts_at,g.id) < (@after,@id::uuid))
		ORDER BY g.starts_at DESC, g.id DESC LIMIT @limit`, pgx.NamedArgs{
		"teams": teamIDs, "members": memberIDs, "personal": f.Mine, "team": nullableID(f.TeamID),
		"from": f.From, "to": f.To, "after": f.AfterStart, "id": nullableID(f.AfterID), "limit": f.Limit + 1,
	})
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PersonalGame, error) {
		var d draft
		var info archiveInfo
		fields := []any{&d.TeamID, &d.ID, &d.Status, &d.TimeZone, &d.City, &d.Note, &d.MinToBook, &d.WaitlistEnabled,
			&d.Version, &d.RosterVersion, &d.snapshot}
		if err := row.Scan(append(fields, info.scanFields()...)...); err != nil {
			return PersonalGame{}, err
		}
		detail, err := info.detail(d, actors[d.TeamID])
		return PersonalGame{Game: detail.Game, Overlaps: []Overlap{}}, err
	})
}
