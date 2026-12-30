package google_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/calendar/provider"
)

// On a colleague's calendar Google's self flag names the colleague, so reads
// must not report the colleague as the account, and an answer must not be sent
// when it is not known which attendee the account is.
func TestSelfOnAColleaguesCalendar(t *testing.T) {
	const when = `"start":{"dateTime":"2026-12-10T10:00:00Z"},"end":{"dateTime":"2026-12-10T11:00:00Z"}`
	listStatus, event, patches := http.StatusOK, "", 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method != http.MethodGet:
			patches++
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/calendarList"):
			w.WriteHeader(listStatus)
			_, _ = w.Write([]byte(`{"items":[{"id":"me@qa.test","primary":true,"accessRole":"owner","timeZone":"UTC"},{"id":"col@qa.test","accessRole":"writer","timeZone":"UTC"}]}`))
		default:
			_, _ = w.Write([]byte(event))
		}
	}))
	t.Cleanup(srv.Close)
	ref := provider.EventRef{CalendarID: "col@qa.test", EventID: "e1"}

	event = `{"id":"e1","etag":"\"1\"",` + when + `,"attendees":[{"email":"col@qa.test","self":true}]}`
	ev, err := newClient(srv).GetEvent(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Organizer.Email != "col@qa.test" || ev.Organizer.Self || ev.Attendees[0].Self || ev.SelfResponse != "" {
		t.Errorf("the colleague was taken for the account: %+v", ev)
	}
	if err := newClient(srv).Respond(context.Background(), ref, provider.RespondDecline, ""); !errors.Is(err, provider.ErrRejected) {
		t.Errorf("answering as the colleague: err = %v, want ErrRejected", err)
	}

	listStatus = http.StatusUnauthorized
	if _, err := newClient(srv).GetEvent(context.Background(), ref); !errors.Is(err, provider.ErrAuth) {
		t.Errorf("GetEvent with no calendar list: err = %v, want ErrAuth", err)
	}
	if err := newClient(srv).Respond(context.Background(), ref, provider.RespondDecline, ""); !errors.Is(err, provider.ErrAuth) {
		t.Errorf("Respond with no calendar list: err = %v, want ErrAuth", err)
	}

	event = `{"id":"e1","status":"cancelled"}`
	if err := newClient(srv).Respond(context.Background(), ref, provider.RespondAccept, ""); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("answering a cancelled event: err = %v, want ErrNotFound", err)
	}
	if patches != 0 {
		t.Errorf("%d writes were sent, want none", patches)
	}
}
