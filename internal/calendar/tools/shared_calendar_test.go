package tools_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/calendar/google"
	"github.com/change-fabric/moose/internal/calendar/provider"
	"github.com/change-fabric/moose/internal/calendar/tools"
)

const (
	me        = "full@example.com"
	colleague = "colleague@example.com"
	teamCal   = "team@group.calendar.google.com"
)

// googleSelf serves one event on calendar cal the way Google does: self marks
// the entry whose address is the calendar the event is on. It returns the
// writes it received.
func googleSelf(t *testing.T, r *inviteRig, cal, creator, organizer string, attendees ...string) *[]string {
	t.Helper()
	person := func(addr string) map[string]any {
		return map[string]any{"email": addr, "self": addr == cal, "responseStatus": "needsAction"}
	}
	list := make([]map[string]any, 0, len(attendees))
	for _, a := range attendees {
		list = append(list, person(a))
	}
	ev := map[string]any{"id": "e1", "etag": `"1"`, "status": "confirmed", "summary": "Plan",
		"start": map[string]any{"dateTime": "2026-03-04T09:00:00Z"}, "end": map[string]any{"dateTime": "2026-03-04T10:00:00Z"},
		"organizer": person(organizer), "creator": person(creator), "attendees": list}
	if organizer == "" {
		delete(ev, "organizer")
	}
	writes := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "/calendarList") {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{
				{"id": me, "primary": true, "accessRole": "owner"}, {"id": colleague, "accessRole": "owner"}, {"id": teamCal, "accessRole": "owner"},
			}})
			return
		}
		if req.Method != http.MethodGet {
			body, _ := io.ReadAll(req.Body)
			*writes = append(*writes, req.Method+" "+string(body))
		}
		if req.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(ev)
	}))
	t.Cleanup(srv.Close)
	r.src.wrap = func(string, provider.Provider) provider.Provider {
		c := google.New(nil)
		c.BaseURL = srv.URL
		return c
	}
	return writes
}

func TestAnEventOnASharedCalendarIsNotTheAccountsOwn(t *testing.T) {
	const direct = "direct"
	for name, tc := range map[string]struct {
		cal, creator, organizer string
		attendees               []string
		want                    string
	}{
		"colleague's event":                       {colleague, colleague, colleague, nil, "organizer_only"},
		"colleague's event, colleague attends":    {colleague, colleague, colleague, []string{colleague}, "organizer_only"},
		"event with no organizer":                 {colleague, colleague, "", nil, "organizer_only"},
		"account organizes, colleague attends":    {colleague, me, me, []string{colleague}, tools.StatusNeedsApproval},
		"account alone on the shared calendar":    {colleague, me, me, []string{me}, direct},
		"own event on a secondary calendar":       {teamCal, me, teamCal, nil, direct},
		"own secondary event with a guest":        {teamCal, me, teamCal, []string{colleague}, tools.StatusNeedsApproval},
		"someone else's event on a team calendar": {teamCal, colleague, teamCal, nil, "organizer_only"},
		"own event on the primary calendar":       {me, me, me, []string{me}, direct},
	} {
		for tool, args := range map[string]map[string]any{
			tools.ToolUpdateEvent: {"title": "Moved"},
			tools.ToolDeleteEvent: {},
		} {
			t.Run(fmt.Sprintf("%s/%s", name, tool), func(t *testing.T) {
				r := newInviteRig(t)
				writes := googleSelf(t, r, tc.cal, tc.creator, tc.organizer, tc.attendees...)
				in := map[string]any{"id": "acc_full:" + tc.cal + "|e1"}
				for k, v := range args {
					in[k] = v
				}
				out, errText := run[tools.WriteOut](t, r.d, tool, in)
				if tc.want == direct {
					if errText != "" || len(*writes) != 1 {
						t.Fatalf("out = %+v %q, writes %v; want one direct write", out, errText, *writes)
					}
					return
				}
				if len(*writes) != 0 {
					t.Fatalf("written with no approval: %v", *writes)
				}
				if got := out.Status + errText; !strings.Contains(got, tc.want) {
					t.Fatalf("got %q, want %s", got, tc.want)
				}
			})
		}
	}
}

func TestRespondOnASharedCalendarAnswersOnlyForTheAccount(t *testing.T) {
	r := newInviteRig(t)
	args := map[string]any{"id": "acc_full:" + colleague + "|e1", "response": "decline"}
	writes := googleSelf(t, r, colleague, "boss@example.com", "boss@example.com", colleague)
	if out, errText := run[tools.RespondOut](t, r.d, tools.ToolRespondToInvite, args); errText == "" || len(*writes) != 0 {
		t.Fatalf("answered for the colleague: %+v, writes %v", out, *writes)
	}
	writes = googleSelf(t, r, colleague, "boss@example.com", "boss@example.com", colleague, me)
	if _, errText := run[tools.RespondOut](t, r.d, tools.ToolRespondToInvite, args); errText != "" || len(*writes) != 1 {
		t.Fatalf("err %q, writes %v", errText, *writes)
	}
	var body struct {
		Attendees []struct{ Email, ResponseStatus string }
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix((*writes)[0], "PATCH ")), &body); err != nil {
		t.Fatal(err)
	}
	for _, a := range body.Attendees {
		if want := map[string]string{colleague: "needsAction", me: "declined"}[a.Email]; a.ResponseStatus != want {
			t.Errorf("%s = %q, want %q", a.Email, a.ResponseStatus, want)
		}
	}
}
