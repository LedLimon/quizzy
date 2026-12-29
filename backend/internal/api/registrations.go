package api

import (
	"io"
	"net/http"
	"net/url"

	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
)

func registerRegistrations(mux *http.ServeMux, path string, sessions identity.Sessions, service roster.Service) {
	handle := WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		key, ok := operationKey(r)
		body, err := io.ReadAll(io.LimitReader(r.Body, 1))
		query, queryErr := url.ParseQuery(r.URL.RawQuery)
		if !ok || err != nil || len(body) != 0 || queryErr != nil {
			WriteError(w, invalid)
			return
		}
		cmd := roster.Command{
			Caller: roster.Session(actor), TeamID: r.PathValue("teamId"), GameID: r.PathValue("gameId"),
			Key: key, Target: r.URL.RequestURI(),
		}
		var result roster.RosterResult
		if r.Method == http.MethodPut {
			result, err = service.Join(r.Context(), roster.JoinCommand{Command: cmd})
		} else {
			warn := query.Get("expectedWarnBeforeLeave")
			if len(query["registrationId"]) != 1 || len(query["expectedStatus"]) != 1 ||
				len(query["expectedWarnBeforeLeave"]) != 1 || (warn != "true" && warn != "false") {
				WriteError(w, invalid)
				return
			}
			result, err = service.Leave(r.Context(), roster.LeaveCommand{
				Command: cmd, RegistrationID: query.Get("registrationId"),
				ExpectedStatus: query.Get("expectedStatus"), ExpectedWarnBeforeLeave: warn == "true",
			})
		}
		if err != nil {
			writeRegistrationError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})
	mux.HandleFunc("PUT "+path, handle)
	mux.HandleFunc("DELETE "+path, handle)
}

func writeRegistrationError(w http.ResponseWriter, err error) {
	var message string
	switch err {
	case roster.ErrInvalid:
		WriteError(w, invalid)
		return
	case roster.ErrFull:
		message = "Мест нет"
	case roster.ErrClosed:
		message = "Запись закрыта"
	case roster.ErrLeaveRequiresCaptain:
		message = roster.LeaveRequiresCaptainMessage
	case roster.ErrStale:
		message = "Запись изменилась. Обнови карточку игры и проверь её ещё раз"
	case roster.ErrStaleOffer:
		message = "Приглашение больше не действует. Обнови карточку игры"
	default:
		WriteError(w, err)
		return
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"code": err.Error(), "message": message, "fieldErrors": []any{}, "requestId": requestID(w),
	})
}
