package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

func RegisterManagement(mux *http.ServeMux, sessions identity.Sessions) {
	registerBooking(mux, sessions)
	const team = "/api/v1/teams/{teamId}"
	handle := func(pattern string, run func(*http.Request, teams.Manager, teams.Command) (any, error)) {
		mux.HandleFunc(pattern, WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
			manager := teams.Manager{Access: sessions.Teams, UserID: actor.UserID,
				CheckSession: func(ctx context.Context, tx pgx.Tx) error { return actor.RequireActive(ctx, tx, sessions.Now) }}
			var cmd teams.Command
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				request, err := gameCommand(w, r)
				if err != nil {
					WriteError(w, err)
					return
				}
				cmd = teams.Command(request)
			}
			result, err := run(r, manager, cmd)
			if err != nil {
				writeManagementError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, result)
		}))
	}
	handle("GET "+team+"/members", func(r *http.Request, m teams.Manager, _ teams.Command) (any, error) {
		var gameID string
		if values, ok := r.URL.Query()["gameId"]; ok {
			if len(values) != 1 || values[0] == "" {
				return nil, invalid
			}
			gameID = values[0]
		}
		items, err := m.Members(r.Context(), r.PathValue("teamId"), gameID)
		return map[string][]teams.Member{"items": items}, err
	})
	handle("PATCH "+team+"/members/{id}", func(r *http.Request, m teams.Manager, cmd teams.Command) (any, error) {
		return m.SetRole(r.Context(), r.PathValue("teamId"), r.PathValue("id"), cmd)
	})
	handle("GET "+team+"/settings", func(r *http.Request, m teams.Manager, _ teams.Command) (any, error) {
		return m.Settings(r.Context(), r.PathValue("teamId"))
	})
	handle("PATCH "+team+"/settings", func(r *http.Request, m teams.Manager, cmd teams.Command) (any, error) {
		return m.UpdateSettings(r.Context(), r.PathValue("teamId"), cmd)
	})
	handle("GET "+team+"/templates", func(r *http.Request, m teams.Manager, _ teams.Command) (any, error) {
		items, err := m.Templates(r.Context(), r.PathValue("teamId"))
		return map[string][]teams.Template{"items": items}, err
	})
	handle("PUT "+team+"/templates/{key}", func(r *http.Request, m teams.Manager, cmd teams.Command) (any, error) {
		return m.SaveTemplate(r.Context(), r.PathValue("teamId"), r.PathValue("key"), cmd)
	})
}

func writeManagementError(w http.ResponseWriter, err error) {
	var code, message string
	switch {
	case errors.Is(err, teams.ErrInvalid):
		WriteError(w, invalid)
		return
	case errors.Is(err, teams.ErrCommandConflict):
		WriteError(w, identity.ErrConflict)
		return
	case errors.Is(err, teams.ErrVersion):
		code, message = "VERSION_CONFLICT", "Данные изменились. Обнови их и повтори запрос"
	case errors.Is(err, teams.ErrLastAdmin):
		code, message = "LAST_ADMIN", "Сначала назначь другого администратора команды"
	default:
		WriteError(w, err)
		return
	}
	writeJSON(w, http.StatusConflict, map[string]any{"code": code, "message": message, "fieldErrors": []any{}, "requestId": uuid.NewString()})
}
