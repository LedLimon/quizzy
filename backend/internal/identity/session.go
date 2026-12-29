// Package identity exchanges verified Telegram data for revocable sessions.
// A session identifies a user, never a role or a set of authorized teams.
package identity

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/teams"
)

var (
	ErrInitData = errors.New("invalid init data")
	ErrExpired  = errors.New("session expired")
	ErrCSRF     = errors.New("invalid csrf token")
	ErrConflict = errors.New("idempotency conflict")
)

type Sessions struct {
	Pool     *pgxpool.Pool
	Teams    teams.Access
	BotToken string
	Now      func() time.Time
}

type Session struct {
	Token     string    `json:"-"`
	CSRF      string    `json:"csrfToken"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// Separate domains for credentials and database lookups. A bot replacement
// or token rotation must invalidate old cookies, including on read-only paths.
func (s Sessions) mac(purpose, input string) []byte {
	mac := hmac.New(sha256.New, []byte(s.BotToken))
	mac.Write([]byte("quizzy/" + purpose + "\x00" + input))
	return mac.Sum(nil)
}

func (s Sessions) credential(purpose, input string) string {
	return base64.RawURLEncoding.EncodeToString(s.mac(purpose, input))
}

func digest(value string) []byte {
	sum := sha256.Sum256([]byte(value))
	return sum[:]
}

func (s Sessions) Login(ctx context.Context, raw, key, target string) (Session, error) {
	now := s.Now().UTC()
	user, start, err := verify(raw, s.BotToken, now)
	if err != nil {
		return Session{}, err
	}
	token := s.credential("session", key+"\x00"+target+"\x00"+raw)
	result := Session{Token: token, CSRF: s.credential("csrf", token)}
	hash := s.mac("lookup", token)
	launch := s.mac("launch", user.signature)
	replay := func() (Session, error) {
		var sameKey, sameRequest, active bool
		err := s.Pool.QueryRow(ctx, `
			SELECT login_key = $2, token_hash = $3, logout_key IS NULL AND expires_at > $4, expires_at
			FROM app_session s JOIN app_user u ON u.id = s.user_id
			WHERE u.telegram_user_id = $1
				AND (login_key = $2 OR (launch_hash = $5 AND logout_key IS NOT NULL))
			ORDER BY login_key = $2 DESC LIMIT 1`,
			user.ID, key, hash, now, launch).Scan(&sameKey, &sameRequest, &active, &result.ExpiresAt)
		if err != nil {
			return Session{}, err
		}
		if sameKey && !sameRequest {
			return Session{}, ErrConflict
		}
		if !active {
			return Session{}, ErrExpired
		}
		result.ExpiresAt = result.ExpiresAt.UTC()
		return result, nil
	}
	if previous, err := replay(); !errors.Is(err, pgx.ErrNoRows) {
		return previous, err
	}
	link, err := s.Teams.CheckLink(ctx, start, user.ID)
	if err != nil {
		return Session{}, err
	}

	// No Telegram calls inside a transaction. A concurrent duplicate rolls
	// back all changes (including profile and membership) before replay.
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := link.Lock(ctx, tx); err != nil {
			return err
		}
		// Keep replay records through session expiry, then reclaim a bounded
		// batch without blocking other logins on the same cleanup work.
		if _, err := tx.Exec(ctx, `
			DELETE FROM app_session WHERE token_hash IN (
				SELECT token_hash FROM app_session WHERE expires_at <= $1
				ORDER BY expires_at LIMIT 32 FOR UPDATE SKIP LOCKED
			)`, now); err != nil {
			return err
		}
		var actor string
		err := tx.QueryRow(ctx, `
			INSERT INTO app_user(telegram_user_id, name, username) VALUES ($1, $2, nullif($3, ''))
			ON CONFLICT (telegram_user_id) DO UPDATE SET name = excluded.name,
				username = excluded.username, updated_at = now(), version = app_user.version + 1
			RETURNING id`, user.ID, strings.TrimSpace(user.FirstName+" "+user.LastName), user.Username).Scan(&actor)
		if err != nil {
			return err
		}
		suggestion, err := link.Apply(ctx, tx)
		if err != nil {
			return err
		}
		// A new operation ID is not evidence of a fresh Telegram launch.
		// Reject a spent launch in the same transaction as the profile and link.
		return tx.QueryRow(ctx, `
			INSERT INTO app_session(token_hash, user_id, suggested_team_id, login_key, expires_at, launch_hash)
			SELECT $1, $2, $3, $4, $5, $6 WHERE NOT EXISTS (
				SELECT 1 FROM app_session WHERE user_id = $2 AND launch_hash = $6 AND logout_key IS NOT NULL
			)
			ON CONFLICT (user_id, login_key) DO NOTHING
			RETURNING expires_at`, hash, actor, suggestion, key, now.Add(time.Hour), launch).Scan(&result.ExpiresAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		previous, err := replay()
		if errors.Is(err, pgx.ErrNoRows) {
			return Session{}, ErrExpired
		}
		return previous, err
	}
	if err != nil {
		return Session{}, err
	}
	result.ExpiresAt = result.ExpiresAt.UTC()
	return result, nil
}

// Actor is the verified caller. The link hint stays private until the
// corresponding membership has been checked for the personal response.
type Actor struct {
	UserID      string  `json:"userId"`
	Name        string  `json:"name"`
	Username    *string `json:"username"`
	hint        *string
	sessionHash []byte
}

type Profile struct {
	Actor
	SuggestedTeamID *string            `json:"suggestedTeamId"`
	Teams           []teams.Membership `json:"teams"`
}

func (s Sessions) Authenticate(ctx context.Context, token string) (Actor, error) {
	if s.BotToken == "" || token == "" {
		return Actor{}, ErrExpired
	}
	actor := Actor{sessionHash: s.mac("lookup", token)}
	err := s.Pool.QueryRow(ctx, `
		SELECT u.id, u.name, u.username, s.suggested_team_id FROM app_session s
		JOIN app_user u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.logout_key IS NULL AND s.expires_at > $2`,
		actor.sessionHash, s.Now()).Scan(&actor.UserID, &actor.Name, &actor.Username, &actor.hint)
	if errors.Is(err, pgx.ErrNoRows) {
		return Actor{}, ErrExpired
	}
	if err != nil {
		return Actor{}, err
	}
	return actor, nil
}

type sessionReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// RequireActive rechecks the exact session after slow membership checks.
// In a transaction the shared lock orders the operation against logout.
func (a Actor) RequireActive(ctx context.Context, db sessionReader, now func() time.Time) error {
	var expires time.Time
	err := db.QueryRow(ctx, `
		SELECT expires_at FROM app_session WHERE token_hash = $1 AND user_id = $2
			AND logout_key IS NULL FOR SHARE`, a.sessionHash, a.UserID).Scan(&expires)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !expires.After(now()) {
		return ErrExpired
	}
	return err
}

func (s Sessions) Me(ctx context.Context, actor Actor) (Profile, error) {
	memberships, err := s.Teams.ForUser(ctx, actor.UserID)
	if err != nil {
		return Profile{}, err
	}
	if err := actor.RequireActive(ctx, s.Pool, s.Now); err != nil {
		return Profile{}, err
	}
	p := Profile{Actor: actor, Teams: memberships}
	for _, m := range memberships {
		if actor.hint != nil && m.TeamID == *actor.hint {
			p.SuggestedTeamID = actor.hint
			break
		}
	}
	return p, nil
}

func (s Sessions) CheckCSRF(token, csrf string) error {
	if !hmac.Equal([]byte(s.credential("csrf", token)), []byte(csrf)) {
		return ErrCSRF
	}
	return nil
}

func (s Sessions) Logout(ctx context.Context, token, key, target string) error {
	// The only operation allowed on a revoked cookie is an exact retry of
	// its own logout. Another session cannot reuse this user's logout key.
	var same bool
	err := s.Pool.QueryRow(ctx, `
		UPDATE app_session SET logout_key = $2, logout_hash = coalesce(logout_hash, $3),
			updated_at = CASE WHEN logout_key IS NULL THEN $4 ELSE updated_at END
		WHERE token_hash = $1 AND expires_at > $4 AND (logout_key IS NULL OR logout_key = $2)
		RETURNING logout_hash = $3`, s.mac("lookup", token), key, digest(target), s.Now()).Scan(&same)
	var dbErr *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrExpired
	case errors.As(err, &dbErr) && dbErr.Code == "23505":
		return ErrConflict
	case err != nil:
		return err
	case !same:
		return ErrConflict
	default:
		return nil
	}
}
