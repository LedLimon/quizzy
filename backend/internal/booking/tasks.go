package booking

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/delivery"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

type Task struct {
	ID           string          `json:"taskId"`
	TeamID       string          `json:"teamId"`
	GameID       *string         `json:"gameId"`
	AssigneeID   *string         `json:"assigneeId"`
	Kind         string          `json:"kind"`
	Status       string          `json:"status"`
	Version      int64           `json:"version"`
	Message      string          `json:"message"`
	Urgent       bool            `json:"urgent"`
	DueAt        *time.Time      `json:"dueAt"`
	Decisions    []string        `json:"decisions"`
	SourceChange json.RawMessage `json:"sourceChange"`
}

type Resolution struct {
	Version  int64  `json:"expectedVersion"`
	Decision string `json:"decision"`
}

// Authorization follows the current assignment, never an old assignee ID.
const assignment = `SELECT g.id FROM game g JOIN team_member m ON m.team_id=g.team_id
	WHERE g.team_id=$1 AND m.id=$2 AND g.captain_id=m.id AND current_captain(g,m)`

const taskQuery = `SELECT t.id, t.team_id, t.game_id, t.assignee_id, t.kind, t.status, t.version,
	t.due_at, t.data, $3 OR assigned.id IS NOT NULL
	FROM captain_task t LEFT JOIN (` + assignment + `) assigned ON assigned.id=t.game_id
	WHERE t.team_id=$1`

func List(ctx context.Context, tx pgx.Tx, a Actor) ([]Task, error) {
	if !a.TeamWide {
		var assigned bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (`+assignment+`)`, a.TeamID, a.MemberID).Scan(&assigned); err != nil {
			return nil, err
		}
		if !assigned {
			return nil, teams.ErrRoleRequired
		}
	}
	rows, err := tx.Query(ctx, taskQuery+` AND t.status='OPEN' AND ($3 OR assigned.id IS NOT NULL)
		ORDER BY t.due_at, t.created_at, t.id`, a.TeamID, a.MemberID, a.TeamWide)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Task, error) { return readTask(row) })
}

// Lock and authorize even when the request may replay a saved response.
func Lock(ctx context.Context, tx pgx.Tx, a Actor, id string) (Task, error) {
	t, err := readTask(tx.QueryRow(ctx, taskQuery+` AND t.id=$4 FOR UPDATE OF t`, a.TeamID, a.MemberID, a.TeamWide, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Task{}, teams.ErrNotFound
	}
	return t, err
}

func readTask(row pgx.Row) (Task, error) {
	var t Task
	var allowed bool
	var data struct {
		MainCount, Minimum int
		Message            string
		RuleID             string
		Urgent             bool
		SourceChange       json.RawMessage
	}
	err := row.Scan(&t.ID, &t.TeamID, &t.GameID, &t.AssigneeID, &t.Kind, &t.Status, &t.Version, &t.DueAt, &data, &allowed)
	if err != nil {
		return Task{}, err
	}
	if !allowed {
		return Task{}, teams.ErrRoleRequired
	}
	t.Decisions = []string{}
	switch t.Kind {
	case "SOURCE_CHANGED", "SOURCE_MISSING", "SOURCE_CANCELLED", "POSSIBLE_DUPLICATE":
		t.Message, t.Urgent, t.SourceChange = data.Message, data.Urgent, data.SourceChange
		if t.Status == "OPEN" && t.SourceChange != nil {
			if t.Kind == "SOURCE_CHANGED" {
				t.Decisions = append(t.Decisions, "ACCEPT_SOURCE")
			}
			t.Decisions = append(t.Decisions, "REJECT_SOURCE")
		}
	case "CHECK_BOOKING", "BOOKING_DEADLINE":
		t.Message = delivery.BookingWarning(data.RuleID, data.MainCount, data.Minimum)
		t.Urgent = t.Kind == "BOOKING_DEADLINE"
		if t.Status == "OPEN" && !t.Urgent {
			t.Decisions = []string{"DONE", "DISMISS"}
		}
	case "BOOK_NOW":
		t.Message = fmt.Sprintf("В составе %d. Минимум для брони набран", data.MainCount)
	case "LOW_ROSTER":
		t.Message = fmt.Sprintf("В составе %d при минимуме %d. Проверь число мест", data.MainCount, data.Minimum)
		if t.Status == "OPEN" {
			t.Decisions = []string{"DONE", "DISMISS"}
		}
	case "BOOKING_DECLINED":
		t.Message = "В брони отказано. Повтори заявку, перенеси или отмени игру"
		t.Urgent = true
	default:
		t.Message, t.Urgent = data.Message, data.Urgent
	}
	return t, nil
}

var ErrDecision = errors.New("decision unavailable for this task")

// Only advisory tasks can be acknowledged directly.
func Resolve(ctx context.Context, tx pgx.Tx, a Actor, t Task, r Resolution) (Task, error) {
	if !slices.Contains(t.Decisions, r.Decision) {
		return Task{}, ErrDecision
	}
	t.Status = "DONE"
	if r.Decision == "DISMISS" || r.Decision == "REJECT_SOURCE" {
		t.Status = "DISMISSED"
	}
	err := tx.QueryRow(ctx, `
		UPDATE captain_task SET status=$3,version=version+1,updated_at=clock_timestamp()
		WHERE team_id=$1 AND id=$2 AND version=$4 AND status='OPEN' RETURNING version`,
		a.TeamID, t.ID, t.Status, r.Version).Scan(&t.Version)
	if err != nil {
		return Task{}, err
	}
	if t.Kind == "LOW_ROSTER" || t.Kind == "CHECK_BOOKING" {
		if _, err := tx.Exec(ctx, `UPDATE delivery_job SET status='SUPERSEDED',lease_until=NULL,updated_at=clock_timestamp()
			WHERE team_id=$1 AND game_id=$2 AND kind=$3 AND payload->>'taskId'=$4
				AND status IN ('PENDING','LEASED')`, a.TeamID, t.GameID, t.Kind, t.ID); err != nil {
			return Task{}, err
		}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO audit_log(team_id,actor_id,action,entity_type,entity_id,changes,created_at)
		VALUES ($1,$2,'TASK_RESOLVED','CAPTAIN_TASK',$3,$4,clock_timestamp())`,
		a.TeamID, a.UserID, t.ID, map[string]any{"version": t.Version, "decision": r.Decision})
	t.Decisions = []string{}
	return t, err
}
