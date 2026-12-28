package api

import (
	"net/http"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
)

func catalogHandler(sessions identity.Sessions, service games.Service) http.HandlerFunc {
	return WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		query := r.URL.Query()
		for _, field := range []string{"provider", "city", "league", "format"} {
			if len(query[field]) > 1 || field == "format" && query.Has(field) && query.Get(field) == "" {
				WriteError(w, invalid)
				return
			}
		}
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
		result, err := service.ListCatalog(r.Context(), r.PathValue("teamId"), actor, catalog.Filters{
			From: from, To: to, City: query.Get("city"), Provider: query.Get("provider"), League: query.Get("league"), Format: query.Get("format"),
		})
		if err != nil {
			writeGameError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})
}
