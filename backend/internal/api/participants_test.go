package api_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/testutil"
)

func TestRoleGrantDuringLookup(t *testing.T) {
	f := managementAPI(t)
	const path = north + "/members"
	body := fmt.Sprintf(`{"changes":[{"memberId":%q,"expectedVersion":1,"role":"CAPTAIN"},{"memberId":%q,"expectedVersion":1,"role":"CAPTAIN"}]}`, f.juliaID, f.peterID)
	transport := http.DefaultTransport
	var during func()
	http.DefaultTransport = botTransport(func(r *http.Request) (*http.Response, error) {
		if r.PostFormValue("user_id") == "5000000008" && during != nil {
			// A second connection can update a previously checked target or
			// the admin while the last getChatMember response is in flight.
			during()
			during = nil
		}
		return transport.RoundTrip(r)
	})
	during = func() {
		f.exec(t, "UPDATE team_member SET version=version+1 WHERE id=$1", f.juliaID)
	}
	checkError(t, gameCall(f.admin, "PATCH", path, uuid.NewString(), body), 409, "VERSION_CONFLICT")
	grant := func() {
		t.Helper()
		checkError(t, gameCall(f.admin, "PATCH", path+"/"+f.peterID, uuid.NewString(), `{"role":"ADMIN","expectedVersion":1}`), 409, "VERSION_CONFLICT")
	}
	during = func() {
		// The supergroup won the setup race. Attaching its old chat
		// changes the binding without changing the team or destination ID.
		ctx := t.Context()
		if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			return teams.MigrateChat(ctx, tx, -77, -1000000000001)
		}); err != nil {
			t.Fatal(err)
		}
	}
	grant()
	during = func() {
		// Revocation followed by a new grant is a different authorization.
		f.exec(t, "UPDATE team_member SET role='PLAYER', version=version+1 WHERE id=$1", f.adminID)
		f.exec(t, "UPDATE team_member SET role='ADMIN', version=version+1 WHERE id=$1", f.adminID)
	}
	grant()
	for _, user := range []int64{5000000005, 5000000008} {
		during = func() {
			// A webhook accepted on the old alias may still await dispatch.
			f.exec(t, `INSERT INTO telegram_inbox(update_id,kind,payload) VALUES ($1,'depart',
				jsonb_build_object('UserID',$1::bigint,'ChatID',-77,'Date',$2::bigint))`, user, f.now.Unix())
		}
		grant()
		f.exec(t, "DELETE FROM telegram_inbox WHERE update_id=$1", user)
	}
	during = func() {
		ctx := t.Context()
		if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			return teams.MembershipChange(ctx, tx, -77, 5000000008, f.now.Unix(), 55, false)
		}); err != nil {
			t.Fatal(err)
		}
	}
	grant()
	f.check(t, "SELECT NOT active FROM team_member WHERE id=$1", f.peterID)
	during = func() {
		f.exec(t, "UPDATE team_member SET role='PLAYER', version=version+1 WHERE id=$1", f.adminID)
	}
	f.exec(t, "UPDATE team_member SET active=true,version=version+1 WHERE id=$1", f.peterID)
	checkError(t, gameCall(f.admin, "PATCH", path+"/"+f.peterID, uuid.NewString(), `{"role":"ADMIN","expectedVersion":3}`), 403, "ROLE_REQUIRED")
	f.check(t, `SELECT bool_and(role='PLAYER') AND NOT EXISTS(SELECT FROM audit_log WHERE action='ROLE_CHANGED')
		FROM team_member WHERE id IN ($1,$2)`, f.juliaID, f.peterID)
}

func TestImportedCaptain(t *testing.T) {
	f := managementAPI(t)
	ctx := t.Context()
	const first, second int64 = -1000000000001, -1000000000002
	var snapshot teams.ParticipantImport
	for _, chat := range []int64{second, first} {
		err := f.pool.QueryRow(ctx, `INSERT INTO telegram_participant_import(team_id,bot_id,chat_id,origin)
            SELECT id,42,chat_id,0 FROM team WHERE chat_id=$1
            RETURNING team_id,request_id,chat_id`, chat).Scan(&snapshot.TeamID, &snapshot.RequestID, &snapshot.ChatID)
		if err != nil {
			t.Fatal(err)
		}
		snapshot.Started = f.now.Add(-time.Hour)
		if err := snapshot.Save(ctx, f.pool, []teams.Participant{{ID: 5000000099, Name: "До входа"}, {ID: testutil.DimaTelegram, Name: "Новое имя"}}); err != nil {
			t.Fatal(err)
		}
	}
	f.check(t, `SELECT count(*)=2 AND count(DISTINCT u.id)=1 AND bool_and(m.role='PLAYER' AND NOT u.can_dm AND u.username IS NULL)
        AND NOT EXISTS(SELECT FROM app_session s JOIN app_user a ON s.user_id=a.id WHERE a.telegram_user_id=5000000099)
        FROM team_member m JOIN app_user u ON u.id=m.user_id WHERE u.telegram_user_id=5000000099`)
	const path = north + "/members"
	type list struct {
		Items []teams.Member `json:"items"`
	}
	find := func(c client) teams.Member {
		t.Helper()
		for _, m := range request[list](t, c, "GET", path, "").Items {
			if m.DisplayName == "До входа" {
				return m
			}
		}
		return teams.Member{}
	}
	candidate := find(f.admin)
	if candidate.Role != "PLAYER" || candidate.Version != 1 || find(f.captain).MemberID != "" {
		t.Fatal("imported picker visibility")
	}
	checkError(t, gameCall(f.julia, "GET", path, "", ""), 403, "ROLE_REQUIRED")
	body := fmt.Sprintf(`{"changes":[{"memberId":%q,"expectedVersion":1,"role":"CAPTAIN"},{"memberId":%q,"expectedVersion":1,"role":"CAPTAIN"}]}`, f.juliaID, candidate.MemberID)
	transport := http.DefaultTransport
	var offline = true
	var checks int
	http.DefaultTransport = botTransport(func(r *http.Request) (*http.Response, error) {
		if r.PostFormValue("user_id") == "5000000099" {
			if r.PostFormValue("chat_id") != "-1000000000001" || !strings.HasSuffix(r.URL.Path, "/getChatMember") {
				t.Fatal("grant probed wrong chat")
			}
			checks++
			if offline {
				return nil, io.ErrUnexpectedEOF
			}
		}
		return transport.RoundTrip(r)
	})
	key := uuid.NewString()
	checkError(t, gameCall(f.captain, "PATCH", path, key, body), 403, "ROLE_REQUIRED")
	if checks != 0 {
		t.Fatal("unauthorized lookup")
	}
	checkError(t, gameCall(f.admin, "PATCH", path, key, body), 503, "MEMBERSHIP_UNAVAILABLE")
	checkError(t, gameCall(f.admin, "PATCH", path+"/"+candidate.MemberID, uuid.NewString(), `{"expectedVersion":1,"role":"ADMIN"}`), 503, "MEMBERSHIP_UNAVAILABLE")
	f.check(t, `SELECT count(*)=2 AND bool_and(role='PLAYER' AND version=1 AND active)
        AND NOT EXISTS(SELECT FROM audit_log WHERE action='ROLE_CHANGED') FROM team_member WHERE id IN ($1,$2)`, candidate.MemberID, f.juliaID)
	offline = false
	for range 2 {
		rec := gameCall(f.admin, "PATCH", path, key, body)
		if rec.Code != 200 {
			t.Fatalf("assign %d %s", rec.Code, rec.Body)
		}
	}
	if checks != 3 {
		t.Fatalf("including replay: %d candidate lookups", checks)
	}
	http.DefaultTransport = transport
	f.check(t, "SELECT count(*)=2 FROM audit_log WHERE action='ROLE_CHANGED'")
	// An omitted captain and a previously known player keep their roles,
	// names and registrations. A newer page must not invalidate versions.
	game := f.publish(t, f.admin, north, f.adminID, 6, false)
	request[any](t, f.admin, "POST", game+"/registrations", memberBody(candidate.MemberID))
	for _, page := range [][]teams.Participant{
		{{ID: testutil.DimaTelegram, Name: "Чужое имя"}},
		{{ID: 5000000099, Name: "Другое имя"}},
	} {
		if err := snapshot.Save(ctx, f.pool, page); err != nil {
			t.Fatal(err)
		}
	}
	f.check(t, `SELECT role='CAPTAIN' AND version=2 AND display_name='До входа'
        AND EXISTS(SELECT FROM registration WHERE member_id=$1 AND status='MAIN') FROM team_member WHERE id=$1`, candidate.MemberID)
	f.check(t, `SELECT role='CAPTAIN' AND display_name='Дима' FROM team_member WHERE user_id=$1 AND team_id=$2`, testutil.Dima, testutil.North)

	anon := client{Handler: f.admin.Handler}
	logged := anon.login(t, uuid.NewString(), signed(newcomer, "north", f.now), f.now.Add(time.Hour))
	profile := request[struct {
		Teams []teams.Membership `json:"teams"`
	}](t, logged, "GET", mePath, "")
	if len(profile.Teams) != 2 {
		t.Fatal("missing or duplicate team")
	}
	for _, m := range profile.Teams {
		if m.TeamID == testutil.North {
			if m.MemberID != candidate.MemberID || !m.CanManageTeam || m.Role != "CAPTAIN" || m.DisplayName != "До входа" {
				t.Fatal("first login lost grant or local name")
			}
		} else if m.TeamID != testutil.Bridges || m.Role != "PLAYER" || m.CanManageTeam {
			t.Fatal("grant leaked across teams")
		}
	}
	request[list](t, logged, "GET", path, "")
	checkError(t, gameCall(logged, "GET", bridges+"/members", "", ""), 403, "ROLE_REQUIRED")
	if find(f.captain).MemberID != candidate.MemberID {
		t.Fatal("confirmed player not visible")
	}
	f.check(t, `SELECT count(*)=2 AND count(DISTINCT u.id)=1 AND bool_and(NOT u.can_dm)
        FROM team_member m JOIN app_user u ON u.id=m.user_id WHERE u.telegram_user_id=5000000099`)

	// A definitive absence goes through the normal departure path even
	// though the pending promotion itself is rejected.
	f.absent = true
	checkError(t, gameCall(f.admin, "PATCH", path+"/"+f.captainID, uuid.NewString(), `{"role":"ADMIN","expectedVersion":1}`), 409, "VERSION_CONFLICT")
	f.check(t, "SELECT NOT active AND role='PLAYER' FROM team_member WHERE id=$1", f.captainID)
	f.check(t, "SELECT active AND role='PLAYER' FROM team_member WHERE team_id=$1 AND user_id=$2", testutil.Bridges, testutil.Dima)
}
