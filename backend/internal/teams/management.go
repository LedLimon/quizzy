package teams

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	ErrInvalid         = errors.New("invalid management request")
	ErrVersion         = errors.New("version conflict")
	ErrLastAdmin       = errors.New("cannot demote last administrator")
	ErrCommandConflict = errors.New("idempotency conflict")
)

// Manager is bound to the authenticated session for one request. The callback
// keeps the session dependency out of teams (identity already uses Access).
type Manager struct {
	Access       Access
	UserID       string
	CheckSession func(context.Context, pgx.Tx) error
}

type Command struct {
	Key, Target string
	Body        []byte
}

func (m Manager) withTeam(ctx context.Context, teamID string, action Action, write bool, run func(pgx.Tx, Membership) error) error {
	for attempt := 1; ; attempt++ {
		err := m.teamAttempt(ctx, teamID, action, write, run)
		var dbErr *pgconn.PgError
		if attempt == 3 || !errors.As(err, &dbErr) || (dbErr.Code != "40P01" && dbErr.Code != "40001") {
			return err
		}
	}
}

func (m Manager) teamAttempt(ctx context.Context, teamID string, action Action, write bool, run func(pgx.Tx, Membership) error) error {
	member, err := m.Access.RequireAccess(ctx, teamID, m.UserID, action)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, m.Access.Pool, func(tx pgx.Tx) error {
		lock := " FOR SHARE"
		if write {
			// Serialize management commands (including simultaneous demotions
			// and disconnect) separately from the roster's schedule revision.
			// The two-key namespace is disjoint from Telegram chat locks.
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(1, hashtext($1))", member.TeamID); err != nil {
				return err
			}
			if action == ChangeRoles {
				// Take the chat lock before any team/member row, in the same
				// order as migration reservations and membership events.
				if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", member.chatID); err != nil {
					return err
				}
				// Keep the chat binding stable against migration and /setup.
				// A Join holding the target member must still be able to
				// update team.schedule_revision before releasing that member.
				lock = " FOR KEY SHARE"
			} else {
				lock = " FOR NO KEY UPDATE"
			}
		}
		var chatID int64
		err := tx.QueryRow(ctx, `SELECT chat_id FROM team WHERE id = $1 AND status = 'ACTIVE'`+lock, member.TeamID).Scan(&chatID)
		if err != nil {
			return lookupError(err)
		}
		if !member.VerifiedForChat(chatID) {
			return ErrNotFound
		}
		err = tx.QueryRow(ctx, `
			SELECT role, version FROM team_member
			WHERE team_id = $1 AND id = $2 AND user_id = $3 AND active FOR SHARE`,
			member.TeamID, member.MemberID, m.UserID).Scan(&member.Role, &member.version)
		if err != nil {
			return lookupError(err)
		}
		if err = m.CheckSession(ctx, tx); err != nil {
			return err
		}
		if !member.allows(action, false) {
			return ErrRoleRequired
		}
		member.setPermissions()
		return run(tx, member)
	})
}

type fields map[string]json.RawMessage

// Consume exact, case-sensitive names. Missing fields and explicit null have
// different meanings, even for nullable properties of replacement objects.
func (f fields) take(name string, dst any) bool {
	return string(f[name]) != "null" && f.nullable(name, dst)
}

func (f fields) nullable(name string, dst any) bool {
	raw, ok := f[name]
	delete(f, name)
	return ok && json.Unmarshal(raw, dst) == nil
}

const maxVersion = 1<<53 - 1

// Authorize again even for a replay. Under the team lock the lookup,
// change, audit and response are one transaction, including first creation.
func change[T any](ctx context.Context, m Manager, teamID string, action Action, operation string, cmd Command,
	apply func(tx pgx.Tx, actor Membership, version int64, input fields) (T, error)) (T, error) {
	return changeCommand(ctx, m, teamID, action, operation, cmd, func(tx pgx.Tx, actor Membership, input fields) (T, error) {
		var version int64
		if !input.take("expectedVersion", &version) || version < 0 || version > maxVersion {
			var zero T
			return zero, ErrInvalid
		}
		return apply(tx, actor, version, input)
	})
}

func changeCommand[T any](ctx context.Context, m Manager, teamID string, action Action, operation string, cmd Command,
	apply func(tx pgx.Tx, actor Membership, input fields) (T, error)) (T, error) {
	var result T
	err := m.withTeam(ctx, teamID, action, true, func(tx pgx.Tx, member Membership) error {
		if !validID(cmd.Key) || !json.Valid(cmd.Body) {
			return ErrInvalid
		}
		decoder := json.NewDecoder(bytes.NewReader(cmd.Body))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			return ErrInvalid
		}
		body, err := json.Marshal(value)
		if err != nil {
			return ErrInvalid
		}
		fingerprint := sha256.Sum256(append([]byte(cmd.Target+"\x00"), body...))
		var same bool
		err = tx.QueryRow(ctx, `
			SELECT fingerprint = $5, response FROM command_result
			WHERE user_id = $1 AND team_id = $2 AND operation = $3 AND key = $4`,
			m.UserID, member.TeamID, operation, cmd.Key, fingerprint[:]).Scan(&same, &result)
		if err == nil {
			if !same {
				return ErrCommandConflict
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var input fields
		if json.Unmarshal(body, &input) != nil || input == nil {
			return ErrInvalid
		}
		result, err = apply(tx, member, input)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO command_result(user_id, team_id, operation, key, fingerprint, response)
			VALUES ($1, $2, $3, $4, $5, $6)`, m.UserID, member.TeamID, operation, cmd.Key, fingerprint[:], result)
		return err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}

func (m Manager) audit(ctx context.Context, tx pgx.Tx, teamID, action, entity, id string, changes map[string]any) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO audit_log(team_id, actor_id, action, entity_type, entity_id, changes)
		VALUES ($1, $2, $3, $4, $5, $6)`, teamID, m.UserID, action, entity, id, changes)
	return err
}
