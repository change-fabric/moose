package accountprov_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/provider"
)

// asMicrosoft turns the fixture's account into a Microsoft one and captures the
// source's log.
func asMicrosoft(f *fixture) *bytes.Buffer {
	var buf bytes.Buffer
	f.acct.Provider = store.ProviderMicrosoft
	f.src.Configs = map[string]*oauth2.Config{store.ProviderMicrosoft: f.src.OAuth}
	f.src.Log = slog.New(slog.NewJSONHandler(&buf, nil))
	return &buf
}

func wantLog(t *testing.T, got string, want, never []string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(got, s) {
			t.Errorf("log lacks %s: %s", s, got)
		}
	}
	for _, s := range never {
		if strings.Contains(got, s) {
			t.Errorf("log leaks %q: %s", s, got)
		}
	}
}

func TestRefusedRefreshLogsTheProviderCodeOnly(t *testing.T) {
	f := newFixture(t, 400, `{"error":"invalid_grant","error_description":"AADSTS70000: scopes refused for a@example.com"}`)
	buf := asMicrosoft(f)
	if _, err := f.src.Token(context.Background(), f.acct); err == nil {
		t.Fatal("refresh succeeded")
	}
	wantLog(t, buf.String(),
		[]string{`"account":"acc_one"`, `"status":400`, `"code":"invalid_grant"`, `"aadsts":"AADSTS70000"`},
		[]string{"the-refresh-token", "sec\"", "a@example.com", "scopes refused"})
}

func TestRejectedGraphRequestLogsStatusAndCodeOnly(t *testing.T) {
	for _, tc := range []struct {
		name, body, code string
		status           int
	}{
		{"coded", `{"error":{"code":"MailboxNotEnabledForRESTAPI","message":"private detail"}}`, "MailboxNotEnabledForRESTAPI", 404},
		{"empty body", "", "", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 200, goodToken)
			buf := asMicrosoft(f)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("request-id", "req-1")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			f.src.GraphBaseURL = srv.URL
			p, err := f.src.Provider(context.Background(), f.acct)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Search(context.Background(), provider.Query{Text: "secret query"}); err == nil {
				t.Fatal("search succeeded")
			}
			wantLog(t, buf.String(),
				[]string{`"account":"acc_one"`, `"code":"` + tc.code + `"`, `"request_id":"req-1"`},
				[]string{"at-1", "private detail", "secret query"})
		})
	}
}
