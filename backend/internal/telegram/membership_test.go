package telegram

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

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
