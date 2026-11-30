//go:build spike

package main

import (
	"fmt"
	"slices"
	"strings"
)

// The fixtures sit in March 2027 so the weekly series crosses the US
// daylight-saving change (14 March 2027) and nothing collides with real plans.
const (
	winStart = "2027-02-28T00:00:00Z"
	winEnd   = "2027-03-21T00:00:00Z"
)

var eventSelect = "id,subject,start,end,isAllDay,type,seriesMasterId,showAs,isCancelled,responseStatus,originalStartTimeZone,originalEndTimeZone,isOrganizer,organizer"

// calFixtures are self-only events (no attendees, so nothing is sent),
// created once per run and deleted at the end.
type calFixtures struct {
	series, allDay, berlin gresp
}

func (s *spike) calendarID() string {
	if s.calID == "" {
		s.calID = gs(s.call("GET", q("/me/calendar", "$select", "id"), nil).JSON, "id")
	}
	return s.calID
}

func (s *spike) createEvent(body map[string]any, opts ...opt) gresp {
	g := s.call("POST", "/me/calendars/"+s.calendarID()+"/events", body, opts...)
	if id := gs(g.JSON, "id"); g.ok() && id != "" {
		s.later(func() { s.call("DELETE", "/me/events/"+id, nil) })
	}
	return g
}

func (s *spike) ensureFixtures() *calFixtures {
	if s.fixtures != nil {
		return s.fixtures
	}
	f := &calFixtures{}
	f.series = s.createEvent(map[string]any{
		"subject":      spikeMarker + " series",
		"start":        map[string]any{"dateTime": "2027-03-01T09:00:00", "timeZone": "America/New_York"},
		"end":          map[string]any{"dateTime": "2027-03-01T09:30:00", "timeZone": "America/New_York"},
		"isReminderOn": false,
		"recurrence": map[string]any{
			"pattern": map[string]any{"type": "weekly", "interval": 1, "daysOfWeek": []string{"monday"}},
			"range":   map[string]any{"type": "numbered", "startDate": "2027-03-01", "numberOfOccurrences": 3, "recurrenceTimeZone": "America/New_York"},
		},
	})
	f.allDay = s.createEvent(map[string]any{
		"subject":      spikeMarker + " all-day",
		"isAllDay":     true,
		"isReminderOn": false,
		"showAs":       "free",
		"start":        map[string]any{"dateTime": "2027-03-02T00:00:00", "timeZone": "UTC"},
		"end":          map[string]any{"dateTime": "2027-03-03T00:00:00", "timeZone": "UTC"},
	})
	f.berlin = s.createEvent(map[string]any{
		"subject":      spikeMarker + " berlin",
		"isReminderOn": false,
		"start":        map[string]any{"dateTime": "2027-03-03T10:00:00", "timeZone": "Europe/Berlin"},
		"end":          map[string]any{"dateTime": "2027-03-03T11:00:00", "timeZone": "Europe/Berlin"},
	})
	s.fixtures = f
	s.note("fixtures_created", map[string]string{"series": f.series.summary(), "all_day": f.allDay.summary(), "berlin": f.berlin.summary()})
	return f
}

func (s *spike) window(top string, opts ...opt) gresp {
	return s.call("GET", q("/me/calendars/"+s.calendarID()+"/calendarView",
		"startDateTime", winStart, "endDateTime", winEnd, "$top", top, "$orderby", "start/dateTime", "$select", eventSelect), nil, opts...)
}

func spikeEvents(g gresp, subject string) []any {
	var out []any
	for _, e := range arr(g.JSON, "value") {
		if gs(e, "subject") == subject {
			out = append(out, e)
		}
	}
	return out
}

func probeCalendarViewWindow(s *spike) (string, string) {
	s.ensureFixtures()
	g := s.window("50", tz("UTC"))
	occ := spikeEvents(g, spikeMarker+" series")
	var starts []string
	for _, o := range occ {
		starts = append(starts, gs(o, "start", "dateTime"))
	}
	s.note("series_occurrence_starts_utc", starts)
	want := []string{"2027-03-01T14:00:00", "2027-03-08T14:00:00", "2027-03-15T13:00:00"}
	ok := len(starts) == 3
	for i := 0; ok && i < 3; i++ {
		ok = strings.HasPrefix(starts[i], want[i])
	}
	return verdict(g.ok() && ok), fmt.Sprintf("calendarView %s; %d spike occurrences, UTC starts %v (want %v across DST)",
		g.summary(), len(occ), starts, want)
}

func probeCalendarViewPaging(s *spike) (string, string) {
	s.ensureFixtures()
	g := s.window("2")
	link := gs(g.JSON, "@odata.nextLink")
	params := nextLinkParams(link)
	var p2 gresp
	if link != "" {
		p2 = s.call("GET", link, nil)
	}
	s.note("nextlink_params", params)
	ok := slices.Contains(params, "$skip") || slices.Contains(params, "$skiptoken")
	return verdict(ok && p2.ok()), fmt.Sprintf("page 1 %s, nextLink params %v, page 2 %s", g.summary(), params, p2.summary())
}

func probeCalendarViewText(s *spike) (string, string) {
	s.ensureFixtures()
	base := "/me/calendars/" + s.calendarID() + "/calendarView"
	search := s.call("GET", q(base, "startDateTime", winStart, "endDateTime", winEnd, "$search", `"moose"`, "$select", "id"), nil)
	filter := s.call("GET", q(base, "startDateTime", winStart, "endDateTime", winEnd, "$filter", "contains(subject,'moose spike')", "$select", "id,subject"), nil)
	s.note("search", search.summary())
	s.note("filter_contains", filter.summary())
	s.note("filter_hits", len(arr(filter.JSON, "value")))
	// The code assumes no server-side text search, so $search must fail.
	return verdict(!search.ok()), fmt.Sprintf("$search %s (%s); $filter contains(subject) %s with %d hits",
		search.summary(), firstLine(gs(search.JSON, "error", "message")), filter.summary(), len(arr(filter.JSON, "value")))
}

func probePreferTimezone(s *spike) (string, string) {
	f := s.ensureFixtures()
	g := s.window("50", tz("Europe/Berlin"))
	ev := spikeEvents(g, spikeMarker+" berlin")
	var zone, start string
	if len(ev) > 0 {
		zone, start = gs(ev[0], "start", "timeZone"), gs(ev[0], "start", "dateTime")
	}
	one := s.call("GET", q("/me/events/"+gs(f.berlin.JSON, "id"), "$select", "start,end"), nil, tz("Europe/Berlin"))
	none := s.call("GET", q("/me/events/"+gs(f.berlin.JSON, "id"), "$select", "start,end"), nil)
	s.note("calendarview_zone", zone)
	s.note("single_zone", gs(one.JSON, "start", "timeZone"))
	s.note("no_prefer_zone", gs(none.JSON, "start", "timeZone"))
	s.note("preference_applied", one.Header.Get("Preference-Applied"))
	ok := zone == "Europe/Berlin" && strings.HasPrefix(start, "2027-03-03T10:00") && gs(one.JSON, "start", "timeZone") == "Europe/Berlin"
	return verdict(ok), fmt.Sprintf("calendarView zone %q start %s; single event zone %q; without Prefer zone %q",
		zone, start, gs(one.JSON, "start", "timeZone"), gs(none.JSON, "start", "timeZone"))
}

func probeBodyTimezone(s *spike) (string, string) {
	f := s.ensureFixtures()
	ok := f.berlin.ok() && f.series.ok()
	return verdict(ok), fmt.Sprintf("create with Europe/Berlin %s (answer zone %q); series with America/New_York %s",
		f.berlin.summary(), gs(f.berlin.JSON, "start", "timeZone"), f.series.summary())
}

func probeOriginalZone(s *spike) (string, string) {
	f := s.ensureFixtures()
	api := s.call("GET", q("/me/events/"+gs(f.berlin.JSON, "id"), "$select", "originalStartTimeZone,originalEndTimeZone"), nil)
	// Zones of the owner's own events (created in Outlook clients) over the next 90 days.
	own := s.call("GET", q("/me/calendarView", "startDateTime", "2026-01-01T00:00:00Z", "endDateTime", "2027-12-31T00:00:00Z",
		"$top", "100", "$select", "originalStartTimeZone,originalEndTimeZone"), nil)
	seen := map[string]int{}
	for _, e := range arr(own.JSON, "value") {
		seen[gs(e, "originalStartTimeZone")]++
	}
	s.rec[len(s.rec)-1].RespBody = map[string]any{"originalStartTimeZone_counts": seen}
	s.note("api_created_original_zone", gs(api.JSON, "originalStartTimeZone"))
	s.note("own_events_original_zones", seen)
	return statusInfo, fmt.Sprintf("API-created with Europe/Berlin reports %q; zones on existing events: %v",
		gs(api.JSON, "originalStartTimeZone"), seen)
}

func probeAllDay(s *spike) (string, string) {
	f := s.ensureFixtures()
	id := gs(f.allDay.JSON, "id")
	var parts []string
	ok := f.allDay.ok()
	for _, z := range []string{"UTC", "Asia/Tokyo", "America/Los_Angeles"} {
		g := s.call("GET", q("/me/events/"+id, "$select", "start,end,isAllDay"), nil, tz(z))
		st, en := gs(g.JSON, "start", "dateTime"), gs(g.JSON, "end", "dateTime")
		parts = append(parts, fmt.Sprintf("%s: %s .. %s", z, st, en))
		ok = ok && strings.HasPrefix(st, "2027-03-02T00:00:00") && strings.HasPrefix(en, "2027-03-03T00:00:00")
	}
	s.note("reads", parts)
	return verdict(ok), strings.Join(parts, "; ")
}

func probeSeriesRecurrence(s *spike) (string, string) {
	f := s.ensureFixtures()
	id := gs(f.series.JSON, "id")
	m := s.call("GET", q("/me/events/"+id, "$select", "type,recurrence"), nil)
	inst := s.call("GET", q("/me/events/"+id+"/instances", "startDateTime", winStart, "endDateTime", winEnd, "$select", "type,recurrence,seriesMasterId"), nil)
	occHasRule := false
	for _, o := range arr(inst.JSON, "value") {
		occHasRule = occHasRule || get(o, "recurrence") != nil
	}
	fdw := gs(m.JSON, "recurrence", "pattern", "firstDayOfWeek")
	s.note("master_type", gs(m.JSON, "type"))
	s.note("first_day_of_week_default", fdw)
	s.note("instances", len(arr(inst.JSON, "value")))
	ok := get(m.JSON, "recurrence") != nil && !occHasRule
	return verdict(ok), fmt.Sprintf("master type %q has recurrence=%v (firstDayOfWeek %q); %d instances, any with recurrence=%v",
		gs(m.JSON, "type"), get(m.JSON, "recurrence") != nil, fdw, len(arr(inst.JSON, "value")), occHasRule)
}

func probeOwnBusy(s *spike) (string, string) {
	s.ensureFixtures()
	g := s.window("100")
	counts := map[string]int{}
	for _, e := range arr(g.JSON, "value") {
		counts["showAs="+gs(e, "showAs")]++
		counts["response="+gs(e, "responseStatus", "response")]++
		counts[fmt.Sprintf("isCancelled=%v", get(e, "isCancelled"))]++
	}
	s.note("counts", counts)
	allDay := spikeEvents(g, spikeMarker+" all-day")
	free := len(allDay) == 1 && gs(allDay[0], "showAs") == "free"
	return verdict(g.ok() && free), fmt.Sprintf("calendarView %s; %v; spike all-day created free reads showAs=free: %v", g.summary(), counts, free)
}

func probeEventImmutableID(s *spike) (string, string) {
	f := s.ensureFixtures()
	created := gs(f.berlin.JSON, "id")
	g := s.window("50")
	var viewID string
	if ev := spikeEvents(g, spikeMarker+" berlin"); len(ev) > 0 {
		viewID = gs(ev[0], "id")
	}
	byCal := s.call("GET", q("/me/calendars/"+s.calendarID()+"/events/"+viewID, "$select", "id"), nil)
	plain := s.call("GET", q("/me/events/"+created, "$select", "id"), nil, withoutImmutable())
	ok := created != "" && viewID == created && byCal.ok() && gs(byCal.JSON, "id") == created
	return verdict(ok), fmt.Sprintf(
		"create id == calendarView id: %v; GET /me/calendars/{id}/events/{id} %s, same id=%v; id without Prefer differs=%v; Graph v1.0 has no event move, so the cross-calendar move is not exercised",
		viewID == created, byCal.summary(), gs(byCal.JSON, "id") == created, gs(plain.JSON, "id") != created)
}

func probeOrganizerField(s *spike) (string, string) {
	f := s.ensureFixtures()
	g := s.call("GET", q("/me/events/"+gs(f.berlin.JSON, "id"), "$select", "isOrganizer,organizer"), nil)
	isOrg := get(g.JSON, "isOrganizer") == true
	orgIsMe := strings.EqualFold(gs(g.JSON, "organizer", "emailAddress", "address"), s.meAddress)
	return verdict(isOrg && orgIsMe), fmt.Sprintf("own event isOrganizer=%v, organizer is the account=%v", isOrg, orgIsMe)
}

func probeTransactionID(s *spike) (string, string) {
	txn := "moose-spike-" + stamp()
	body := func() map[string]any {
		return map[string]any{
			"subject":       spikeMarker + " transaction-id",
			"transactionId": txn,
			"isReminderOn":  false,
			"start":         map[string]any{"dateTime": "2027-03-05T12:00:00", "timeZone": "UTC"},
			"end":           map[string]any{"dateTime": "2027-03-05T12:30:00", "timeZone": "UTC"},
		}
	}
	a := s.createEvent(body())
	b := s.createEvent(body())
	lookup := s.call("GET", q("/me/calendars/"+s.calendarID()+"/events", "$filter", "transactionId eq '"+txn+"'", "$select", "id"), nil)
	same := gs(a.JSON, "id") != "" && gs(a.JSON, "id") == gs(b.JSON, "id")
	return verdict(same), fmt.Sprintf("first %s, replay %s, replay returned the same event=%v; $filter transactionId %s with %d hits",
		a.summary(), b.summary(), same, lookup.summary(), len(arr(lookup.JSON, "value")))
}

func probeTeamsMeeting(s *spike) (string, string) {
	g := s.createEvent(map[string]any{
		"subject":               spikeMarker + " teams",
		"isReminderOn":          false,
		"isOnlineMeeting":       true,
		"onlineMeetingProvider": "teamsForBusiness",
		"start":                 map[string]any{"dateTime": "2027-03-05T14:00:00", "timeZone": "UTC"},
		"end":                   map[string]any{"dateTime": "2027-03-05T14:30:00", "timeZone": "UTC"},
	})
	cal := s.call("GET", q("/me/calendar", "$select", "allowedOnlineMeetingProviders,defaultOnlineMeetingProvider"), nil)
	join := gs(g.JSON, "onlineMeeting", "joinUrl") != ""
	return statusInfo, fmt.Sprintf("create %s, isOnlineMeeting=%v, provider %q, join URL present=%v; calendar allows %v",
		g.summary(), get(g.JSON, "isOnlineMeeting"), gs(g.JSON, "onlineMeetingProvider"), join, get(cal.JSON, "allowedOnlineMeetingProviders"))
}

func probeGetSchedule(s *spike) (string, string) {
	g := s.call("POST", "/me/calendar/getSchedule", map[string]any{
		"schedules":                []string{s.meAddress, s.attendee, "nobody@example.invalid"},
		"startTime":                map[string]any{"dateTime": "2027-03-01T00:00:00", "timeZone": "UTC"},
		"endTime":                  map[string]any{"dateTime": "2027-03-08T00:00:00", "timeZone": "UTC"},
		"availabilityViewInterval": 30,
	})
	var per []string
	for _, v := range arr(g.JSON, "value") {
		per = append(per, fmt.Sprintf("%d items, error %q", len(arr(v, "scheduleItems")), gs(v, "error", "responseCode")))
	}
	return statusInfo, fmt.Sprintf("getSchedule %s (%s); per schedule [self, attendee, nonexistent]: %v",
		g.summary(), firstLine(gs(g.JSON, "error", "message")), per)
}

// probeCalendarPreconditions creates one event with the attendee, makes its
// first etag stale with a silent change, and checks that PATCH, DELETE and
// cancel each answer 412 to the stale etag. It then cancels with the fresh
// etag, which mails the attendee one cancellation.
func probeCalendarPreconditions(s *spike) (string, string) {
	ev := s.call("POST", "/me/calendars/"+s.calendarID()+"/events", map[string]any{
		"subject":      spikeMarker + " calendar-preconditions",
		"isReminderOn": false,
		"start":        map[string]any{"dateTime": "2027-03-04T15:00:00", "timeZone": "UTC"},
		"end":          map[string]any{"dateTime": "2027-03-04T15:30:00", "timeZone": "UTC"},
		"attendees":    []map[string]any{{"emailAddress": map[string]any{"address": s.attendee}, "type": "required"}},
		"body":         map[string]any{"contentType": "text", "content": "moose spike: precondition test, a cancellation follows."},
	})
	if !ev.ok() {
		return statusFail, "create: " + ev.summary()
	}
	id := gs(ev.JSON, "id")
	stale := gs(ev.JSON, "@odata.etag")
	// A change attendees are not told about, to move the etag on.
	bump := s.call("PATCH", "/me/events/"+id, map[string]any{"categories": []string{"moose spike"}}, header("If-Match", stale))
	fresh := gs(bump.JSON, "@odata.etag")
	cleaned := false
	cleanup := func() {
		if cleaned {
			return
		}
		cur := s.call("GET", q("/me/events/"+id, "$select", "id"), nil)
		if cur.Status == 404 {
			cleaned = true
			return
		}
		tag := gs(cur.JSON, "@odata.etag")
		c := s.call("POST", "/me/events/"+id+"/cancel", map[string]any{"comment": "moose spike cleanup"}, header("If-Match", tag))
		s.note("cleanup_cancel_fresh_etag", c.summary())
		if !c.ok() {
			d := s.call("DELETE", "/me/events/"+id, nil, header("If-Match", tag))
			s.note("cleanup_delete_fresh_etag", d.summary())
		}
		cleaned = true
	}
	s.later(cleanup)

	patch := s.call("PATCH", "/me/events/"+id, map[string]any{"subject": spikeMarker + " SHOULD NOT APPLY"}, header("If-Match", stale))
	del := s.call("DELETE", "/me/events/"+id, nil, header("If-Match", stale))
	cancel := s.call("POST", "/me/events/"+id+"/cancel", map[string]any{"comment": "moose spike stale"}, header("If-Match", stale))
	after := s.call("GET", q("/me/events/"+id, "$select", "subject,isCancelled"), nil)
	survived := after.ok() && gs(after.JSON, "subject") == spikeMarker+" calendar-preconditions" && get(after.JSON, "isCancelled") != true
	cleanup()

	res := map[string]string{"patch": patch.summary(), "delete": del.summary(), "cancel": cancel.summary()}
	s.note("bump_with_fresh_etag", bump.summary())
	s.note("etag_changed_by_bump", fresh != "" && fresh != stale)
	s.note("stale_results", res)
	s.note("event_unchanged_after_stale_writes", survived)
	ok := patch.Status == 412 && del.Status == 412 && cancel.Status == 412 && survived
	return verdict(ok), fmt.Sprintf("etag moved=%v; stale If-Match: PATCH %s, DELETE %s, cancel %s; event unchanged=%v; cleanup %v. Check the attendee inbox: expect one invite and one cancellation, no update",
		fresh != "" && fresh != stale, patch.summary(), del.summary(), cancel.summary(), survived, s.notes["cleanup_cancel_fresh_etag"])
}
