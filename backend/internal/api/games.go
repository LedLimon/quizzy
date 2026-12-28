package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
)

func RegisterGames(mux *http.ServeMux, sessions identity.Sessions, service games.Service) {
	const collection = "/api/v1/teams/{teamId}/games"
	const item = collection + "/{gameId}"

	mux.HandleFunc("POST "+collection, WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		cmd, err := gameCommand(w, r)
		if err != nil {
			WriteError(w, err)
			return
		}
		detail, err := service.CreateDraft(r.Context(), r.PathValue("teamId"), actor.UserID, cmd)
		if err != nil {
			writeGameError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, detail)
	}))
	mux.HandleFunc("GET "+item, WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		detail, err := service.GetDraft(r.Context(), r.PathValue("teamId"), r.PathValue("gameId"), actor.UserID)
		if err != nil {
			writeGameError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, detail)
	}))
	mux.HandleFunc("GET /api/v1/teams/{teamId}/manage/games", WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		from, err := timeFilter(r, "from")
		if err != nil {
			writeGameError(w, err)
			return
		}
		to, err := timeFilter(r, "to")
		if err != nil {
			writeGameError(w, err)
			return
		}
		items, err := service.ListDrafts(r.Context(), r.PathValue("teamId"), actor.UserID, from, to)
		if err != nil {
			writeGameError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string][]games.Game{"items": items})
	}))
	mux.HandleFunc("PATCH "+item, WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		cmd, err := gameCommand(w, r)
		if err != nil {
			WriteError(w, err)
			return
		}
		detail, err := service.EditDraft(r.Context(), r.PathValue("teamId"), r.PathValue("gameId"), actor.UserID, cmd)
		if err != nil {
			writeGameError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, detail)
	}))
}

func timeFilter(r *http.Request, field string) (*time.Time, error) {
	values := r.URL.Query()[field]
	if len(values) == 0 {
		return nil, nil
	}
	value, err := time.Parse(time.RFC3339Nano, values[0])
	if err != nil || len(values) != 1 || value.UTC().Year() < 1 || value.UTC().Year() > 9999 {
		return nil, &games.ValidationError{Field: field, Message: "Укажи время с часовым смещением"}
	}
	return &value, nil
}

func gameCommand(w http.ResponseWriter, r *http.Request) (games.Command, error) {
	key, ok := operationKey(r)
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if !ok || err != nil || media != "application/json" {
		return games.Command{}, invalid
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
	if err != nil {
		return games.Command{}, invalid
	}
	return games.Command{Key: key, Target: r.URL.RequestURI(), Body: body}, nil
}

func writeGameError(w http.ResponseWriter, err error) {
	var validation *games.ValidationError
	fieldErrors := []map[string]string{}
	var status int
	var code, message string
	switch {
	case errors.As(err, &validation):
		status, code, message = 422, "VALIDATION_ERROR", validation.Message
		if validation.Field != "" {
			fieldErrors = append(fieldErrors, map[string]string{"field": validation.Field, "message": validation.Message})
		}
	case errors.Is(err, games.ErrVersion):
		status, code, message = 409, "VERSION_CONFLICT", "Перечитай игру перед изменением"
	case errors.Is(err, games.ErrState):
		status, code, message = 409, "INVALID_STATE", "Игра больше не черновик"
	default:
		WriteError(w, err)
		return
	}
	writeJSON(w, status, map[string]any{
		"code": code, "message": message, "fieldErrors": fieldErrors, "requestId": uuid.NewString(),
	})
}
