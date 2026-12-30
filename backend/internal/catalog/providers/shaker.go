package providers

import (
	"encoding/json"
	"time"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/PuerkitoBio/goquery"
	"github.com/google/uuid"
)

type shakerGame struct {
	ID, Number, Name, Status, Visibility string
	EventTime                            string `json:"event_time"`
	Price                                json.Number
	Min                                  *int `json:"min_members_count"`
	Max                                  *int `json:"max_members_count"`
}

type shakerPlace struct {
	Game         string `json:"game_id"`
	Name, Street string
	House        string `json:"house_number"`
}

// These keys belong to the public HTML snapshot. No API requests are made.
func parseShaker(doc *goquery.Document, b *catalog.ImportBatch, source catalog.Source) error {
	var page struct {
		Props struct {
			PageProps struct {
				Store [][]json.RawMessage
			}
		}
	}
	script := doc.Find("script#__NEXT_DATA__")
	if script.Length() != 1 || json.Unmarshal([]byte(script.Text()), &page) != nil {
		return catalog.ErrSchedule
	}
	var city struct{ Alias, Name string }
	var games []shakerGame
	var places []shakerPlace
	for _, pair := range page.Props.PageProps.Store {
		var key string
		if len(pair) != 2 || json.Unmarshal(pair[0], &key) != nil {
			return catalog.ErrSchedule
		}
		var dest any
		switch key {
		case "GET/city/spb":
			dest = &city
		case "GET/games/search":
			dest = &games
		case "GET/games/venue/:venue/search":
			dest = &places
		default:
			continue
		}
		if json.Unmarshal(pair[1], dest) != nil {
			return catalog.ErrSchedule
		}
	}
	if city.Alias != "spb" || city.Name != club60City || games == nil || places == nil {
		return catalog.ErrSchedule
	}
	venues := make(map[string]shakerPlace)
	for _, place := range places {
		if prev, ok := venues[place.Game]; ok && prev != place {
			return catalog.ErrSchedule
		}
		venues[place.Game] = place
	}
	for _, game := range games {
		if game.Status == "Finish" || game.Visibility == "Hidden" {
			continue
		}
		if game.Visibility != "Visible" || uuid.Validate(game.ID) != nil || clean(game.Name) == "" {
			b.Warn("Шейкер Квиз: неполная карточка")
			continue
		}
		// In the embedded schedule the wall clock already matches the published
		// Moscow time, even though its serialization ends in a literal Z.
		at, err := time.ParseInLocation("2006-01-02T15:04:05Z", game.EventTime, b.FromInclusive.Location())
		if err != nil {
			b.WarnEvent(game.ID, "Шейкер Квиз: неизвестный формат времени")
			continue
		}
		if at.Before(b.FromInclusive) || !at.Before(b.ToExclusive) {
			continue
		}
		place := venues[game.ID]
		if clean(place.Name) == "" || clean(place.Street) == "" {
			b.WarnEvent(game.ID, "Шейкер Квиз: не найдена площадка игры")
			continue
		}
		e := catalog.ExternalQuizEvent{
			Organizer: "Шейкер Квиз", Series: clean(game.Name), Number: clean(game.Number),
			ExternalKey: game.ID, EventURL: source.URL + "#games", StartsAt: at,
			Format: "OFFLINE", Venue: clean(place.Name), Address: clean(place.Street + " " + place.House),
			Price: rubles(game.Price.String(), "PER_PERSON"),
		}
		e.Title = e.Series
		if e.Number != "" {
			e.Title += " №" + e.Number
		}
		switch game.Status {
		case "Publish":
		case "Reserve":
			e.Title += " · резерв"
		case "Invite":
			e.Title += " · по приглашению"
		default:
			b.WarnEvent(game.ID, "Шейкер Квиз: неизвестный статус игры")
			continue
		}
		if game.Min != nil && *game.Min > 0 {
			e.MinPlayers = game.Min
		}
		if game.Max != nil && *game.Max > 0 {
			e.MaxPlayers = game.Max
		}
		if e.MaxPlayers != nil && e.MinPlayers != nil && *e.MaxPlayers < *e.MinPlayers {
			b.WarnEvent(game.ID, "Шейкер Квиз: противоречивые ограничения состава")
			continue
		}
		b.AddEvent(e, source)
	}
	return nil
}
