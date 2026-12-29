package api

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
)

func registerSeatOffers(mux *http.ServeMux, path string, sessions identity.Sessions, service roster.Service) {
	command := func(r *http.Request, actor identity.Actor) roster.Command {
		return roster.Command{Caller: roster.Session(actor), TeamID: r.PathValue("teamId"),
			GameID: r.PathValue("gameId"), Target: r.URL.RequestURI()}
	}
	mux.HandleFunc("GET "+path, WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		items, err := service.SeatOffers(r.Context(), command(r, actor))
		if err != nil {
			writeRegistrationError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string][]roster.SeatOffer{"items": items})
	}))
	mux.HandleFunc("POST "+path+"/{offerId}/answer", WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		request, err := gameCommand(w, r)
		var fields map[string]string
		if err != nil || json.Unmarshal(request.Body, &fields) != nil || len(fields) != 1 {
			WriteError(w, invalid)
			return
		}
		cmd := roster.OfferCommand{Command: command(r, actor), OfferID: r.PathValue("offerId")}
		cmd.Key = request.Key
		result, err := service.AnswerOffer(r.Context(), roster.AnswerCommand{OfferCommand: cmd, Answer: fields["answer"]})
		if err != nil {
			writeRegistrationError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}))
	mux.HandleFunc("POST "+path+"/{offerId}/pass", WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		key, ok := operationKey(r)
		body, err := io.ReadAll(io.LimitReader(r.Body, 1))
		if !ok || err != nil || len(body) != 0 {
			WriteError(w, invalid)
			return
		}
		cmd := roster.OfferCommand{Command: command(r, actor), OfferID: r.PathValue("offerId")}
		cmd.Key = key
		result, err := service.PassOffer(r.Context(), cmd)
		if err != nil {
			writeRegistrationError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}))
}
