package games

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

type Result struct {
	Score                   *json.Number `json:"score"`
	Place                   *int32       `json:"place"`
	TotalTeams              *int32       `json:"totalTeams"`
	AttendedRegistrationIDs []string     `json:"attendedRegistrationIds"`
	Version                 int64        `json:"version"`
	UpdatedAt               time.Time    `json:"updatedAt"`
}

// The game lock serializes even two first saves, when there is no result
// row yet. Recheck authority before replaying a previously saved response.
func (s Service) SaveResult(ctx context.Context, teamID, gameID string, caller identity.Actor, cmd Command) (Result, error) {
	if !validID(gameID) {
		return Result{}, teams.ErrNotFound
	}
	cmd.Target = gameID + "\x00" + cmd.Target
	var result Result
	err := s.withActor(ctx, teamID, caller, teams.Participate, gameTx{writeIDs: []string{gameID}}, func(tx pgx.Tx, a actor) error {
		var d draft
		var viewer teams.Membership
		var assigned bool
		var version int64
		err := tx.QueryRow(ctx, `SELECT g.id, g.status, g.roster_snapshot, m.role,
				coalesce(current_captain(g,m),false), coalesce(r.version,0)
			FROM game g JOIN team_member m ON m.team_id=g.team_id AND m.id=$3
			LEFT JOIN game_result r ON r.team_id=g.team_id AND r.game_id=g.id
			WHERE g.team_id=$1 AND g.id=$2`, a.teamID, gameID, a.memberID).
			Scan(&d.ID, &d.Status, &d.snapshot, &viewer.Role, &assigned, &version)
		if errors.Is(err, pgx.ErrNoRows) {
			return teams.ErrNotFound
		}
		if err != nil {
			return err
		}
		if !viewer.CanEditResult(assigned) {
			return teams.ErrRoleRequired
		}
		if d.Status != "FINISHED" || d.snapshot == nil || d.snapshot.FrozenAt.IsZero() {
			return ErrState
		}
		result, err = runCommand(ctx, tx, a, "saveResult", cmd, func(body []byte) (Result, error) {
			r, err := parseResult(body, version, d.snapshot.Lineup)
			if err != nil {
				return Result{}, err
			}
			if err := r.replace(ctx, tx, a, d); err != nil {
				return Result{}, err
			}
			return r, nil
		})
		return err
	})
	return result, err
}

func parseResult(body []byte, version int64, lineup Lineup) (Result, error) {
	var input struct {
		Result
		ExpectedVersion int64 `json:"expectedVersion"`
	}
	fields, err := decodeObject(body, &input, "expectedVersion", "attendedRegistrationIds")
	if err != nil {
		return Result{}, err
	}
	switch {
	case !exactFields(fields, "score", "place", "totalTeams", "attendedRegistrationIds", "expectedVersion"):
		return Result{}, invalidField("", "Передай все поля итогов")
	case input.ExpectedVersion < 0 || input.ExpectedVersion > maxExactInteger:
		return Result{}, invalidField("expectedVersion", "Укажи версию итогов от нуля")
	case input.ExpectedVersion != version:
		return Result{}, ErrVersion
	case input.Place != nil && *input.Place < 1:
		return Result{}, invalidField("place", "Укажи место от 1")
	case input.TotalTeams != nil && *input.TotalTeams < 1:
		return Result{}, invalidField("totalTeams", "Укажи число команд от 1")
	case input.Place != nil && input.TotalTeams != nil && *input.Place > *input.TotalTeams:
		return Result{}, invalidField("place", "Место не может быть больше числа команд")
	}
	if input.Score != nil {
		// json.Number also accepts quoted numbers. Keep the decimal itself
		// exact all the way to NUMERIC and reject strings on the wire.
		if score, err := input.Score.Float64(); fields["score"][0] == '"' || err != nil || score < 0 {
			return Result{}, invalidField("score", "Укажи баллы числом от нуля")
		}
	}

	eligible := make(map[string]bool, len(lineup.Main)+len(lineup.Waitlist))
	for _, group := range [][]Participant{lineup.Main, lineup.Waitlist} {
		for _, person := range group {
			eligible[person.RegistrationID] = true
		}
	}
	for i, id := range input.AttendedRegistrationIDs {
		id = strings.ToLower(id)
		if !eligible[id] {
			return Result{}, invalidField("attendedRegistrationIds", "Выбери каждого участника из состава или резерва не больше одного раза")
		}
		delete(eligible, id)
		input.AttendedRegistrationIDs[i] = id
	}
	// Attendance is a set. Use the same stable order as the archive query.
	slices.Sort(input.AttendedRegistrationIDs)
	return input.Result, nil
}

func (r *Result) replace(ctx context.Context, tx pgx.Tx, a actor, d draft) error {
	err := tx.QueryRow(ctx, `
		INSERT INTO game_result(team_id, game_id, score, place, total_teams, updated_by)
		VALUES ($1, $2, $3::text::numeric, $4, $5, $6)
		ON CONFLICT (team_id, game_id) DO UPDATE SET
			score=excluded.score, place=excluded.place, total_teams=excluded.total_teams,
			updated_by=excluded.updated_by, updated_at=excluded.updated_at, version=game_result.version+1
		RETURNING score::text, version, updated_at`,
		a.teamID, d.ID, r.Score, r.Place, r.TotalTeams, a.memberID).Scan(&r.Score, &r.Version, &r.UpdatedAt)
	var dbErr *pgconn.PgError
	if errors.As(err, &dbErr) && (dbErr.Code == "22003" || dbErr.ConstraintName == "game_result_score_check") {
		return invalidField("score", "Проверь значение баллов")
	}
	if err != nil {
		return err
	}
	r.UpdatedAt = r.UpdatedAt.UTC()

	// A substitution changes attendance even when the headcount stays the
	// same. Audit only the affected registration IDs, without names.
	var added, removed []string
	err = tx.QueryRow(ctx, `
		WITH removed AS (
			DELETE FROM game_attendance
			WHERE team_id=$1 AND game_id=$2 AND registration_id<>ALL($3::uuid[])
			RETURNING registration_id
		), added AS (
			INSERT INTO game_attendance(team_id, game_id, registration_id)
			SELECT $1, $2, unnest($3::uuid[])
			ON CONFLICT (game_id, registration_id) DO NOTHING
			RETURNING registration_id
		)
		SELECT ARRAY(SELECT registration_id::text FROM added), ARRAY(SELECT registration_id::text FROM removed)`,
		a.teamID, d.ID, r.AttendedRegistrationIDs).Scan(&added, &removed)
	if err != nil {
		return err
	}
	return audit(ctx, tx, a, d, "GAME_RESULT_SAVED", map[string]any{
		"previousVersion": r.Version - 1, "version": r.Version, "score": r.Score,
		"place": r.Place, "totalTeams": r.TotalTeams, "added": added, "removed": removed,
	})
}
