package api

import (
	"context"
	"net/http"

	"github.com/LedLimon/quizzy/backend/internal/booking"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
)

func registerBooking(mux *http.ServeMux, sessions identity.Sessions) {
	const team = "/api/v1/teams/{teamId}"
	service := games.Service{Pool: sessions.Pool, Access: sessions.Teams}
	mux.HandleFunc("GET "+team+"/tasks", WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		items, err := service.ListTasks(r.Context(), r.PathValue("teamId"), actor)
		if err != nil {
			writeGameError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string][]booking.Task{"items": items})
	}))
	mux.HandleFunc("PUT "+team+"/games/{gameId}/booking", bookingHandler(sessions, "gameId", service.SetBooking))
	mux.HandleFunc("POST "+team+"/tasks/{id}/resolve", bookingHandler(sessions, "id", service.ResolveTask))
}

func bookingHandler[T any](sessions identity.Sessions, id string, run func(context.Context, string, string, identity.Actor, games.Command) (T, error)) http.HandlerFunc {
	return WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		cmd, err := gameCommand(w, r)
		if err != nil {
			WriteError(w, err)
			return
		}
		result, err := run(r.Context(), r.PathValue("teamId"), r.PathValue(id), actor, cmd)
		if err != nil {
			writeGameError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})
}
