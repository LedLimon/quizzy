package api_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/games"
	"github.com/LedLimon/quizzy/backend/internal/testutil/catalogweek"
)

func TestClearInactiveCreatorHTTP(t *testing.T) {
	f := managementAPI(t)
	catalogweek.New(f.now).Import(t, f.pool, "initial")
	const collection = north + "/games"
	const preview = north + "/schedule/preview"
	const publish = north + "/schedule/publish"
	const clear = `{"expectedVersion":1,"clearInactiveCreator":true,"fields":{}}`
	item := request[catalog.Suggestions](t, f.captain, "GET", north+"/catalog", "").Items[0]
	imported := request[games.Detail](t, f.captain, "POST", collection, fmt.Sprintf(
		`{"catalogEventId":%q,"catalogVersion":%d,"joinCreator":true,"fields":{"captainId":%q,"note":"Зал","bookingStatus":"CONFIRMED","confirmedSeats":6}}`,
		item.ID, item.Version, f.peterID))
	manual := request[games.Detail](t, f.captain, "POST", collection, fmt.Sprintf(
		`{"joinCreator":true,"fields":{"title":"Онлайн","format":"ONLINE","instructions":"В чате","startsAt":%q}}`, f.start))
	path := collection + "/" + imported.Game.ID
	second := collection + "/" + manual.Game.ID
	drafts := fmt.Sprintf(`"drafts":[{"gameId":%q,"expectedVersion":1},{"gameId":%q,"expectedVersion":1}]`, imported.Game.ID, manual.Game.ID)
	confirm := func(version string) string {
		return "{" + drafts + `,"expectedPreviewVersion":"` + version + `"}`
	}
	old := request[games.Preview](t, f.admin, "POST", preview, "{"+drafts+"}")
	f.absent = true
	checkError(t, gameCall(f.captain, "GET", path, "", ""), 404, "NOT_FOUND")
	for _, action := range []struct{ path, body string }{{preview, "{" + drafts + "}"}, {publish, confirm(old.PreviewVersion)}} {
		rec := gameCall(f.admin, "POST", action.path, uuid.NewString(), action.body)
		var problem struct{ Code, GameID, Message string }
		if rec.Code != 409 || json.Unmarshal(rec.Body.Bytes(), &problem) != nil || problem.Code != "CREATOR_INACTIVE" ||
			(problem.GameID != imported.Game.ID && problem.GameID != manual.Game.ID) || problem.Message == "" {
			t.Fatalf("missing draft conflict: %d %s", rec.Code, rec.Body)
		}
	}
	f.check(t, `SELECT NOT EXISTS(SELECT FROM publication) AND NOT EXISTS(SELECT FROM registration)`)
	checkError(t, gameCall(f.julia, "PATCH", path, uuid.NewString(), clear), 404, "NOT_FOUND")
	checkError(t, gameCall(f.eva, "PATCH", bridges+"/games/"+imported.Game.ID, uuid.NewString(), clear), 404, "NOT_FOUND")
	blocked := request[games.Detail](t, f.admin, "GET", path, "")
	if !blocked.Management.InactiveCreator {
		t.Fatal("editor cannot identify invalid opt-in")
	}
	key := uuid.NewString()
	res := gameCall(f.admin, "PATCH", path, key, clear)
	var saved games.Detail
	imported.Game.Version++
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &saved) != nil || !reflect.DeepEqual(saved, imported) {
		t.Fatalf("unexpected correction: %d %s, expected %+v", res.Code, res.Body, imported)
	}
	if replay := gameCall(f.admin, "PATCH", path, key, clear); replay.Body.String() != res.Body.String() {
		t.Fatalf("replay: %s", replay.Body)
	}
	checkError(t, gameCall(f.admin, "PATCH", second, key, clear), 409, "IDEMPOTENCY_CONFLICT")
	checkError(t, gameCall(f.admin, "PATCH", path, uuid.NewString(), clear), 409, "VERSION_CONFLICT")
	f.check(t, `SELECT (SELECT count(*)=1 FROM audit_log a JOIN team_member m ON a.actor_id=m.user_id
		WHERE m.id=$1 AND a.entity_id=$2 AND a.action='GAME_DRAFT_EDITED' AND a.changes->'fields' ? 'joinCreator')
		AND (SELECT original_version=accepted_version AND NOT overrides ? 'joinCreator'
		FROM game_source_snapshot WHERE game_id=$2)`, f.adminID, imported.Game.ID)
	drafts = strings.Replace(drafts, `"expectedVersion":1`, `"expectedVersion":2`, 1)
	rec := gameCall(f.admin, "POST", preview, uuid.NewString(), "{"+drafts+"}")
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), manual.Game.ID) {
		t.Fatalf("remaining conflict: %s", rec.Body)
	}
	request[games.Detail](t, f.admin, "PATCH", second, strings.Replace(clear, "{}", `{"captainId":"`+f.adminID+`"}`, 1))
	checkError(t, gameCall(f.admin, "POST", publish, uuid.NewString(), confirm(old.PreviewVersion)), 409, "VERSION_CONFLICT")
	drafts = strings.ReplaceAll(drafts, `"expectedVersion":1`, `"expectedVersion":2`)
	checkError(t, gameCall(f.admin, "POST", publish, uuid.NewString(), confirm(old.PreviewVersion)), 409, "VERSION_CONFLICT")
	fresh := request[games.Preview](t, f.admin, "POST", preview, "{"+drafts+"}")
	pub := request[games.Publication](t, f.admin, "POST", publish, confirm(fresh.PreviewVersion))
	if len(pub.GameIDs) != 2 || fresh.Games[0].Roster.MainCount != 0 || fresh.Games[1].Roster.MainCount != 0 {
		t.Fatal(pub, fresh.Games)
	}
	f.check(t, `SELECT count(*)=2 AND bool_and(status='PUBLISHED' AND join_creator_id IS NULL)
		AND NOT EXISTS(SELECT FROM registration) FROM game`)
	checkError(t, gameCall(f.admin, "PATCH", path, uuid.NewString(), clear), 409, "INVALID_STATE")
}

func TestConcurrentCreatorCorrection(t *testing.T) {
	f := managementAPI(t)
	d := request[games.Detail](t, f.captain, "POST", north+"/games", fmt.Sprintf(
		`{"joinCreator":true,"fields":{"title":"Игра","startsAt":%q,"captainId":%q}}`, f.start, f.peterID))
	path := north + "/games/" + d.Game.ID
	f.absent = true
	checkError(t, gameCall(f.captain, "GET", path, "", ""), 404, "NOT_FOUND")
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	patch := func(c client, body string) {
		<-start
		results <- gameCall(c, "PATCH", path, uuid.NewString(), body)
	}
	go patch(f.peter, `{"expectedVersion":1,"clearInactiveCreator":true,"fields":{}}`)
	go patch(f.admin, `{"expectedVersion":1,"fields":{"title":"Правка"}}`)
	close(start)
	winner, loser := <-results, <-results
	if winner.Code != 200 {
		winner, loser = loser, winner
	}
	checkError(t, loser, 409, "VERSION_CONFLICT")
	current := request[games.Detail](t, f.admin, "GET", path, "")
	if winner.Code != 200 || current.Game.Version != 2 || current.Management.InactiveCreator != (current.Game.Conditions.Title == "Правка") {
		t.Fatalf("lost update: %s, %+v", winner.Body, current)
	}
}
