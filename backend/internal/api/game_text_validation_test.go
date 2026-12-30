package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/testutil/catalogweek"
)

func TestGameTextValidationHTTP(t *testing.T) {
	f := managementAPI(t)
	const collection = north + "/games"
	const ordinaryTitle = `"title":"Игра"`
	const ordinaryPrice = `"unit":"UNKNOWN","amountKopecks":null`
	const extraPrice = `"kind":"OTHER","unit":"UNKNOWN","amountKopecks":null`
	postBody := func(fields string) string {
		return fmt.Sprintf(`{"joinCreator":false,"fields":{"startsAt":%q,"showPrice":false,%s}}`, f.start, fields)
	}
	checkField := func(t *testing.T, rec *httptest.ResponseRecorder, field string) {
		t.Helper()
		var data struct {
			Code, Message, RequestID string
			FieldErrors              []struct{ Field, Message string }
		}
		if rec.Code != http.StatusUnprocessableEntity || json.Unmarshal(rec.Body.Bytes(), &data) != nil ||
			data.Code != "VALIDATION_ERROR" || data.Message == "" || data.RequestID == "" ||
			len(data.FieldErrors) != 1 || data.FieldErrors[0].Field != field || data.FieldErrors[0].Message == "" {
			t.Errorf("expected validation error for %s, got %d %s", field, rec.Code, rec.Body)
		}
	}
	type persisted struct {
		games                        string
		audits, commands, deliveries int
	}
	snapshot := func(t *testing.T) persisted {
		t.Helper()
		var p persisted
		err := f.pool.QueryRow(t.Context(), `SELECT
			coalesce((SELECT jsonb_agg(to_jsonb(g) ORDER BY id) FROM game g), '[]'::jsonb)::text,
			(SELECT count(*) FROM audit_log),
			(SELECT count(*) FROM command_result),
			(SELECT count(*) FROM delivery_job)`).Scan(&p.games, &p.audits, &p.commands, &p.deliveries)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	cases := []struct{ field, fields string }{
		{"title", `"title":"Игра\u0000"`},
		{"organizer", `"organizer":"Клуб\u0000"`},
		{"series", `"series":"Кино\u0000"`},
		{"league", `"league":"Лига\u0000"`},
		{"number", `"number":"12\u0000"`},
		{"season", `"season":"Зима\u0000"`},
		{"venue", `"venue":"Кафе\u0000"`},
		{"address", `"address":"Улица\u0000"`},
		{"instructions", `"instructions":"В чате\u0000"`},
		{"note", `"note":"Заметка\u0000"`},
		{"limitCorrectionReason", `"limitCorrectionReason":"Уточнили\u0000"`},
		{"price.unit", `"price":{"unit":"UNKNOWN\u0000","amountKopecks":null,"sourceText":null,"extra":null}`},
		{"price.sourceText", `"price":{` + ordinaryPrice + `,"sourceText":"Бесплатно\u0000","extra":null}`},
		{"price.extra.description", `"price":{` + ordinaryPrice + `,"sourceText":null,"extra":{` + extraPrice + `,"description":"Доплата\u0000"}}`},
	}
	postKey := uuid.NewString()
	t.Run("POST", func(t *testing.T) {
		for _, tc := range cases {
			t.Run(tc.field, func(t *testing.T) {
				fields, key := tc.fields, uuid.NewString()
				if tc.field == "title" {
					key = postKey
				} else {
					fields = ordinaryTitle + "," + fields
				}
				before := snapshot(t)
				checkField(t, gameCall(f.captain, http.MethodPost, collection, key, postBody(fields)), "fields."+tc.field)
				if snapshot(t) != before {
					t.Fatal("rejected creation changed the database")
				}
			})
		}
		t.Run("templateKey", func(t *testing.T) {
			before := snapshot(t)
			body := `{"templateKey":"template\u0000",` + postBody(ordinaryTitle)[1:]
			checkField(t, gameCall(f.captain, http.MethodPost, collection, uuid.NewString(), body), "templateKey")
			if snapshot(t) != before {
				t.Fatal("rejected template key changed the database")
			}
		})
		t.Run("catalog limit correction", func(t *testing.T) {
			catalogweek.New(f.now).Import(t, f.pool, "initial")
			var id string
			var version int64
			err := f.pool.QueryRow(t.Context(), `UPDATE catalog_event SET data=jsonb_set(data,'{MaxPlayers}','8'::jsonb)
				WHERE id=(SELECT id FROM catalog_event ORDER BY starts_at LIMIT 1) RETURNING id, version`).Scan(&id, &version)
			if err != nil {
				t.Fatal(err)
			}
			before := snapshot(t)
			body := fmt.Sprintf(`{"catalogEventId":%q,"catalogVersion":%d,"joinCreator":false,
				"fields":{"organizerLimit":6,"limitCorrectionReason":"Уточнили\u0000"}}`, id, version)
			checkField(t, gameCall(f.captain, http.MethodPost, collection, uuid.NewString(), body), "fields.limitCorrectionReason")
			if snapshot(t) != before {
				t.Fatal("rejected catalog draft changed the database")
			}
		})
	})

	// Retrying with a corrected body and the same key must create a game.
	const validTitle = "  Игра 🎲\nВторой тур  "
	const literal = `\u0000`
	const goodFields = `"title":"  Игра 🎲\nВторой тур  ","address":null,"note":"","price":{` + ordinaryPrice + `,"sourceText":"\\u0000","extra":null}`
	created := gameCall(f.captain, http.MethodPost, collection, postKey, postBody(goodFields))
	var draft games.Detail
	if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &draft) != nil || draft.Game.ID == "" {
		t.Fatalf("corrected POST: %d %s", created.Code, created.Body)
	}
	f.check(t, `SELECT title=$2 AND details->'address'='null'::jsonb AND note='' AND details->'price'->>'sourceText'=$3
		FROM game WHERE id=$1`, draft.Game.ID, validTitle, literal)

	// An edit to a published game could also enqueue an update to the chat.
	path := f.publish(t, f.captain, north, f.captainID, 4, false)
	get := request[games.Detail](t, f.captain, http.MethodGet, path, "")
	patchKey := uuid.NewString()
	t.Run("PATCH", func(t *testing.T) {
		for _, tc := range cases {
			t.Run(tc.field, func(t *testing.T) {
				key := uuid.NewString()
				if tc.field == "title" {
					key = patchKey
				}
				before := snapshot(t)
				body := f.edit(int(get.Game.Version), `"showPrice":false,`+tc.fields)
				checkField(t, gameCall(f.captain, http.MethodPatch, path, key, body), "fields."+tc.field)
				if snapshot(t) != before {
					t.Fatal("rejected edit changed the database")
				}
			})
		}
	})
	updated := gameCall(f.captain, http.MethodPatch, path, patchKey, f.edit(int(get.Game.Version), `"showPrice":false,`+goodFields))
	if updated.Code != http.StatusOK {
		t.Fatalf("corrected PATCH: %d %s", updated.Code, updated.Body)
	}
	f.check(t, `SELECT title=$2 AND details->'address'='null'::jsonb AND note='' AND details->'price'->>'sourceText'=$3
		AND version=$4 AND NOT show_price FROM game WHERE id=$1`, get.Game.ID, validTitle, literal, get.Game.Version+1)
}
