package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

const cookieName = "quizzy_session"

var invalid = errors.New("invalid request")
var origin = http.NewCrossOriginProtection()

func RegisterAuth(mux *http.ServeMux, sessions identity.Sessions) {
	mux.HandleFunc("POST /api/v1/auth/telegram", func(w http.ResponseWriter, r *http.Request) {
		key, ok := operationKey(r)
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if !ok || err != nil || media != "application/json" || origin.Check(r) != nil {
			WriteError(w, invalid)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
		var login map[string]string
		if err != nil || json.Unmarshal(body, &login) != nil || len(login) != 1 || login["initData"] == "" {
			WriteError(w, invalid)
			return
		}
		session, err := sessions.Login(r.Context(), login["initData"], key, r.URL.RequestURI())
		if err != nil {
			WriteError(w, err)
			return
		}
		http.SetCookie(w, sessionCookie(session.Token, session.ExpiresAt))
		writeJSON(w, http.StatusOK, session)
	})
	mux.HandleFunc("GET /api/v1/me", WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		profile, err := sessions.Me(r.Context(), actor)
		if err != nil {
			WriteError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, profile)
	}))
	// Logout also accepts an exact retry with the just-revoked cookie.
	mux.HandleFunc("POST /api/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		token, err := sessionToken(sessions, r)
		if err != nil {
			WriteError(w, err)
			return
		}
		key, ok := operationKey(r)
		body, err := io.ReadAll(io.LimitReader(r.Body, 1))
		if !ok || err != nil || len(body) != 0 {
			WriteError(w, invalid)
			return
		}
		if err := sessions.Logout(r.Context(), token, key, r.URL.RequestURI()); err != nil {
			WriteError(w, err)
			return
		}
		http.SetCookie(w, sessionCookie("", time.Unix(1, 0)))
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	})
}

// WithSession authenticates the caller before any team lookup. Team handlers
// must check the requested action using actor.UserID and the scoped team ID.
func WithSession(s identity.Sessions, next func(http.ResponseWriter, *http.Request, identity.Actor)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, err := sessionToken(s, r)
		if err != nil {
			WriteError(w, err)
			return
		}
		actor, err := s.Authenticate(r.Context(), token)
		if err != nil {
			WriteError(w, err)
			return
		}
		next(w, r, actor)
	}
}

func sessionToken(s identity.Sessions, r *http.Request) (string, error) {
	cookies := r.CookiesNamed(cookieName)
	if len(cookies) != 1 || cookies[0].Value == "" {
		return "", identity.ErrExpired
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if origin.Check(r) != nil || len(r.Header.Values("X-CSRF-Token")) != 1 {
			return "", identity.ErrCSRF
		}
		if err := s.CheckCSRF(cookies[0].Value, r.Header.Get("X-CSRF-Token")); err != nil {
			return "", err
		}
	}
	return cookies[0].Value, nil
}

func sessionCookie(token string, expires time.Time) *http.Cookie {
	// The Mini App may be embedded in Telegram Web on another site.
	cookie := &http.Cookie{Name: cookieName, Value: token, Path: "/api/v1", Expires: expires,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteNoneMode}
	if token == "" {
		cookie.MaxAge = -1
	}
	return cookie
}

func operationKey(r *http.Request) (string, bool) {
	raw := r.Header.Get("Idempotency-Key")
	if len(r.Header.Values("Idempotency-Key")) != 1 || len(raw) != 36 {
		return "", false
	}
	key, err := uuid.Parse(raw)
	return key.String(), err == nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

// WriteError uses a closed list. Database and Telegram errors may contain
// secrets or identifying details and must not be echoed or logged verbatim.
func WriteError(w http.ResponseWriter, err error) {
	requestID := uuid.NewString()
	var status int
	var code, message string
	switch {
	case errors.Is(err, teams.ErrUnavailable):
		status, code, message = http.StatusServiceUnavailable, "MEMBERSHIP_UNAVAILABLE", "Проверка недоступна. Повтори позже"
	case errors.Is(err, invalid):
		status, code, message = 422, "VALIDATION_ERROR", "Проверь данные запроса"
	case errors.Is(err, identity.ErrExpired):
		status, code, message = 401, "SESSION_EXPIRED", "Открой приложение заново"
	case errors.Is(err, identity.ErrInitData):
		status, code, message = 401, "INVALID_INIT_DATA", "Не удалось подтвердить вход"
	case errors.Is(err, identity.ErrCSRF):
		status, code, message = 403, "INVALID_CSRF", "Не удалось подтвердить запрос"
	case errors.Is(err, identity.ErrConflict):
		status, code, message = 409, "IDEMPOTENCY_CONFLICT", "Ключ уже использован для другого запроса"
	case errors.Is(err, teams.ErrRoleRequired):
		status, code, message = 403, "ROLE_REQUIRED", "Недостаточно прав"
	case errors.Is(err, teams.ErrNotFound):
		status, code, message = 404, "NOT_FOUND", "Ресурс не найден"
	default:
		status, code, message = http.StatusInternalServerError, "INTERNAL_ERROR", "Ошибка сервера. Повтори запрос позже"
		cause := "internal"
		var dbErr *pgconn.PgError
		if errors.As(err, &dbErr) {
			cause = "postgres"
			switch dbErr.Code {
			case "40P01", "40001", "23505", "23503", "23514":
				cause += "/" + dbErr.Code
			}
		}
		slog.Error("API request failed", "requestId", requestID, "cause", cause)
	}
	writeJSON(w, status, map[string]any{"code": code, "message": message, "fieldErrors": []any{}, "requestId": requestID})
}
