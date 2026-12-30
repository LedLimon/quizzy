package api

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
)

func RegisterGames(mux *http.ServeMux, sessions identity.Sessions, service games.Service) {
	const team = "/api/v1/teams/{teamId}"
	const collection = team + "/games"
	const item = collection + "/{gameId}"

	mux.HandleFunc("GET "+team+"/catalog", catalogHandler(sessions, service))

	mux.HandleFunc("POST "+team+"/schedule/preview", scheduleHandler(sessions, service.Preview))
	mux.HandleFunc("POST "+team+"/schedule/publish", scheduleHandler(sessions, service.Publish))
	mux.HandleFunc("PUT "+item+"/result", bookingHandler(sessions, "gameId", service.SaveResult))
	mux.HandleFunc("POST "+item+"/cancel", bookingHandler(sessions, "gameId", service.CancelGame))
	mux.HandleFunc("POST "+item+"/reminders", WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		key, ok := operationKey(r)
		body, err := io.ReadAll(io.LimitReader(r.Body, 1))
		if !ok || err != nil || len(body) != 0 {
			WriteError(w, invalid)
			return
		}
		cmd := games.Command{Key: key, Target: r.URL.RequestURI()}
		queued, err := service.SendReminder(r.Context(), r.PathValue("teamId"), r.PathValue("gameId"), actor, cmd)
		if err != nil {
			writeGameError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, queued)
	}))
	mux.HandleFunc("GET "+team+"/publications", WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		items, err := service.ListPublications(r.Context(), r.PathValue("teamId"), actor)
		if err != nil {
			writeGameError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string][]games.Publication{"items": items})
	}))
	repair := WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		key, ok := operationKey(r)
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
		media, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if !ok || err != nil || (len(body) != 0 && (mediaErr != nil || media != "application/json")) {
			WriteError(w, invalid)
			return
		}
		cmd := games.Command{Key: key, Target: r.URL.RequestURI(), Body: body}
		if id := r.PathValue("publicationId"); id != "" {
			pub, err := service.RepairPublication(r.Context(), r.PathValue("teamId"), id, actor, cmd)
			if err != nil {
				writeGameError(w, err)
				return
			}
			writeJSON(w, http.StatusAccepted, pub)
			return
		}
		pin, err := service.RepairPin(r.Context(), r.PathValue("teamId"), actor, cmd)
		if err != nil {
			writeGameError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, pin)
	})
	mux.HandleFunc("POST "+team+"/pin/repair", repair)
	mux.HandleFunc("POST "+team+"/publications/{publicationId}/repair", repair)

	mux.HandleFunc("POST "+collection, WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		cmd, err := gameCommand(w, r)
		if err != nil {
			WriteError(w, err)
			return
		}
		detail, err := service.CreateDraft(r.Context(), r.PathValue("teamId"), actor, cmd)
		if err != nil {
			writeGameError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, detail)
	}))
	mux.HandleFunc("GET /api/v1/games", playerGames(sessions, service, false))
	mux.HandleFunc("GET /api/v1/me/games", playerGames(sessions, service, true))
	mux.HandleFunc("GET "+item, WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		detail, err := service.GetGame(r.Context(), r.PathValue("teamId"), r.PathValue("gameId"), actor)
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
		items, err := service.ListManagedGames(r.Context(), r.PathValue("teamId"), actor, from, to)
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
		detail, err := service.EditGame(r.Context(), r.PathValue("teamId"), r.PathValue("gameId"), actor, cmd)
		if err != nil {
			writeGameError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, detail)
	}))
	registrations := roster.Service{DB: service.Pool, Access: service.Access}
	registerRegistrations(mux, item+"/registrations/me", sessions, registrations)
	registerSeatOffers(mux, item+"/seat-offers", sessions, registrations)
}

func scheduleHandler[T any](sessions identity.Sessions, run func(context.Context, string, identity.Actor, games.Command) (T, error)) http.HandlerFunc {
	return WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		cmd, err := gameCommand(w, r)
		if err != nil {
			WriteError(w, err)
			return
		}
		result, err := run(r.Context(), r.PathValue("teamId"), actor, cmd)
		if err != nil {
			writeGameError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})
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
	var unavailable *games.CatalogUnavailable
	var creator *games.InactiveCreator
	fieldErrors := []map[string]string{}
	var status int
	var code, message string
	switch {
	case errors.As(err, &creator):
		writeJSON(w, http.StatusConflict, map[string]any{
			"code": "CREATOR_INACTIVE", "gameId": creator.GameID, "message": creator.Error(),
			"fieldErrors": fieldErrors, "requestId": requestID(w),
		})
		return
	case errors.As(err, &validation):
		status, code, message = 422, "VALIDATION_ERROR", validation.Message
		if validation.Field != "" {
			fieldErrors = append(fieldErrors, map[string]string{"field": validation.Field, "message": validation.Message})
		}
	case errors.Is(err, games.ErrVersion):
		status, code, message = 409, "VERSION_CONFLICT", "Условия изменились. Обнови данные и проверь их ещё раз"
	case errors.Is(err, telegram.ErrPinOverflow):
		status, code, message = 409, "PIN_TOO_LARGE", "Даже сокращённое сообщение не помещается. Выбери меньше игр"
	case errors.Is(err, games.ErrPinUnknown):
		status, code, message = 409, "INVALID_STATE", "Обнови статус публикации и проверь сообщение в чате"
	case errors.Is(err, roster.ErrCapacity):
		status, code, message = 409, "CAPACITY_BELOW_ROSTER", "Лимит меньше числа мест в составе и по действующим приглашениям"
	case errors.Is(err, roster.ErrMinimumAboveSeats):
		status, code, message = 422, "VALIDATION_ERROR", "Минимум превышает число подтверждённых мест"
		fieldErrors = append(fieldErrors, map[string]string{"field": "fields.minToBook", "message": message})
	case errors.Is(err, roster.ErrWaitlistNotEmpty):
		status, code, message = 409, "WAITLIST_NOT_EMPTY", "Сначала освободи резерв"
	case errors.As(err, &unavailable):
		status, code, message = 409, "INVALID_STATE", unavailable.Reason
	case errors.Is(err, games.ErrState):
		status, code, message = 409, "INVALID_STATE", "Эту игру уже нельзя изменить"
	default:
		WriteError(w, err)
		return
	}
	writeJSON(w, status, map[string]any{
		"code": code, "message": message, "fieldErrors": fieldErrors, "requestId": requestID(w),
	})
}
