package api

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/identity"
)

type gamePage[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"nextCursor"`
}

func playerGames(sessions identity.Sessions, service games.Service, mine bool) http.HandlerFunc {
	return WithSession(sessions, func(w http.ResponseWriter, r *http.Request, actor identity.Actor) {
		filter, err := scheduleFilter(r, mine)
		if err != nil {
			writeGameError(w, err)
			return
		}
		items, err := service.PlayerGames(r.Context(), actor, filter)
		if err != nil {
			writeGameError(w, err)
			return
		}
		var next *string
		if len(items) > filter.Limit {
			items = items[:filter.Limit]
			last := items[len(items)-1].Game
			next = new(scheduleCursor(last.Conditions.StartsAt, last.ID))
		}
		if mine {
			writeJSON(w, http.StatusOK, gamePage[games.PersonalGame]{items, next})
			return
		}
		list := make([]games.Game, len(items))
		for i, item := range items {
			list[i] = item.Game
		}
		writeJSON(w, http.StatusOK, gamePage[games.Game]{list, next})
	})
}

func scheduleCursor(start time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(start.UTC().Format(time.RFC3339Nano) + "/" + id))
}

func scheduleFilter(r *http.Request, mine bool) (games.ScheduleFilter, error) {
	f := games.ScheduleFilter{Mine: mine, Limit: 20}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return f, invalid
	}
	for key, values := range q {
		if len(values) != 1 || values[0] == "" {
			return f, invalid
		}
		value := values[0]
		switch key {
		case "view":
			if value != "schedule" && value != "archive" {
				return f, invalid
			}
			f.Archive = value == "archive"
		case "teamId":
			if len(value) != 36 || uuid.Validate(value) != nil {
				return f, invalid
			}
			f.TeamID = strings.ToLower(value)
		case "from", "to":
			instant, err := timeFilter(r, key)
			if err != nil {
				return f, err
			}
			if key == "from" {
				f.From = instant
			} else {
				f.To = instant
			}
		case "available", "notJoined":
			if mine || (value != "true" && value != "false") {
				return f, invalid
			}
			if key == "available" {
				f.Available = value == "true"
			} else {
				f.NotJoined = value == "true"
			}
		case "limit":
			f.Limit, err = strconv.Atoi(value)
			if err != nil || f.Limit < 1 || f.Limit > 100 {
				return f, invalid
			}
		case "cursor":
			raw, err := base64.RawURLEncoding.DecodeString(value)
			start, id, ok := strings.Cut(string(raw), "/")
			if err != nil || !ok || len(id) != 36 || uuid.Validate(id) != nil {
				return f, invalid
			}
			at, err := time.Parse(time.RFC3339Nano, start)
			if err != nil || at.Year() < 1 || scheduleCursor(at, id) != value {
				return f, invalid
			}
			f.AfterStart, f.AfterID = &at, id
		default:
			return f, invalid
		}
	}
	if f.From != nil && f.To != nil && !f.To.After(*f.From) {
		return f, &games.ValidationError{Field: "to", Message: "Верхняя граница должна быть позже нижней"}
	}
	return f, nil
}
