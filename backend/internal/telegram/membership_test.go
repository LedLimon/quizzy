package telegram

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestAllowedGroups(t *testing.T) {
	calls := 0
	member := Membership{Token: "synthetic", TestChatIDs: map[int64]bool{-1: true},
		Transport: transport(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.PostFormValue("chat_id") != "-1" {
				t.Fatal("sent outside test group")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":true}`))}, nil
		})}
	for _, id := range []string{"-1", "-2", "2", "@channel", ""} {
		err := member.call(t.Context(), "sendMessage", url.Values{"chat_id": {id}}, nil, time.Second)
		if (err == nil) != (id == "-1") {
			t.Fatalf("unexpected result for %q", id)
		}
	}
	if calls != 1 {
		t.Fatal("expected one allowed request")
	}
	// Outsiders and migrations out of the test set must never reach the inbox.
	updates := Updates{Client: Client{Membership: member}}
	id := int64(42)
	for _, m := range []message{
		{Chat: chat{ID: -2, Type: "group"}, Text: "/setup", From: user{ID: 1}},
		{Chat: chat{ID: -1, Type: "group"}, MigrateTo: -3},
	} {
		if err := updates.save(t.Context(), update{ID: &id, Message: &m}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMembership(t *testing.T) {
	const token = "synthetic-secret"
	for _, tc := range []struct {
		status       string
		extra        string
		want, failed bool
	}{
		{"member", "", true, false},
		{"administrator", "", true, false},
		{"creator", "", true, false},
		{"restricted", `,"is_member":true`, true, false},
		{"restricted", `,"is_member":false`, false, false},
		{"restricted", "", false, true},
		{"left", "", false, false},
		{"kicked", "", false, false},
		{"unexpected", "", false, true},
	} {
		body := `{"ok":true,"result":{"user":{"id":5000000003},"status":"` + tc.status + `"` + tc.extra + `}}`
		adapter := Membership{Token: token, Transport: transport(func(r *http.Request) (*http.Response, error) {
			if r.Method != "POST" || r.URL.Path != "/bot"+token+"/getChatMember" ||
				r.PostFormValue("chat_id") != "-1000000000001" || r.PostFormValue("user_id") != "5000000003" {
				t.Fatal("invalid membership request")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		present, err := adapter.IsMember(t.Context(), -1000000000001, 5000000003)
		if present != tc.want || (err != nil) != tc.failed {
			t.Errorf("unexpected result for %s", tc.status)
		}
	}
	for _, body := range []string{"", `{"ok":false}`, `{"ok":true,"result":{"user":{"id":2},"status":"left"}}`, `{"ok":`} {
		adapter := Membership{Token: token, Transport: transport(func(r *http.Request) (*http.Response, error) {
			if body == "" {
				return nil, errors.New(r.URL.String())
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		if ok, err := adapter.IsMember(context.Background(), -1, 1); ok || err != unavailable {
			t.Fatal("failure must be sanitized and leave membership unknown")
		}
	}
}
