//go:build spike

// Command moose-graph-spike runs live Microsoft Graph probes against one real
// mailbox and writes redacted evidence for each row of
// docs/microsoft-graph-spike.md. The account owner runs it; see that doc.
//
//	./scripts/go run -tags spike ./cmd/moose-graph-spike -account-type msa -attendee <addr>
//
// Sign-in uses the OAuth 2.0 device code flow (no redirect URI, no secret).
// Tokens stay in memory and are never printed or written.
//
// Evidence goes to internal/email/graph/testdata/spike/msa/ (-out to change;
// use -account-type work -out .../spike/work for a work account), redacted,
// one <row>.json per probe plus findings.json. Review it before committing.
// -list prints the rows; -only row1,row2 runs a subset.
//
// A full run sends the attendee three messages from send-correlation, one
// Bcc copy from sent-copy-fields, and one invitation then one cancellation
// from calendar-preconditions. An update between those two means a stale-etag
// write leaked through. Everything the spike creates is deleted at the end,
// including after Ctrl-C between probes.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	statusPass = "PASS"
	statusFail = "FAIL"
	statusInfo = "INFO"
)

type result struct {
	Row      string `json:"row"`
	Status   string `json:"status"`
	Observed string `json:"observed"`
	Evidence string `json:"evidence,omitempty"`
}

type probe struct {
	row           string
	needsAttendee bool
	fn            func(*spike) (status, observed string)
}

type spike struct {
	ctx         context.Context
	hc          *http.Client
	tok         *tokenSet
	firstClaims map[string]any
	acct        string
	attendee    string
	out         string
	red         *redactor

	meAddress string // mail, falling back to userPrincipalName
	folders   map[string]string
	calID     string
	fixtures  *calFixtures

	rec      []exchange
	notes    map[string]any
	cleanups []func()
}

func probes() []probe {
	return []probe{
		{"msa-address", false, probeMSAAddress},
		{"id-token-unsigned-read", false, probeIDTokenRead},
		{"scope-report", false, probeScopeReport},
		{"msa-calendar-shared-scope", false, probeSharedScope},
		{"calendar-403", false, probeCalendar403},
		{"wellknown-folders", false, probeWellKnownFolders},
		{"immutable-id", false, probeImmutableID},
		{"search-immutable-id", false, probeSearchImmutableID},
		{"search-filter", false, probeSearchFilter},
		{"inefficient-filter", false, probeInefficientFilter},
		{"kql-quoting", false, probeKQLQuoting},
		{"paging", false, probePaging},
		{"message-references", false, probeMessageReferences},
		{"attachment-value", false, probeAttachmentValue},
		{"draft-create-fields", true, probeDraftCreateFields},
		{"draft-value-headers", false, probeDraftValueHeaders},
		{"draft-permanent-delete", false, probeDraftPermanentDelete},
		{"draft-reply-headers", false, probeDraftReplyHeaders},
		{"send-rejection-codes", false, probeSendRejection},
		{"send-correlation", true, probeSendCorrelation},
		{"sent-copy-fields", true, probeSentCopyFields},
		{"calendarview-window", false, probeCalendarViewWindow},
		{"calendarview-paging", false, probeCalendarViewPaging},
		{"calendarview-text", false, probeCalendarViewText},
		{"prefer-timezone-iana", false, probePreferTimezone},
		{"graph-body-timezone-iana", false, probeBodyTimezone},
		{"event-original-zone", false, probeOriginalZone},
		{"all-day-dates", false, probeAllDay},
		{"series-recurrence", false, probeSeriesRecurrence},
		{"own-busy-showas", false, probeOwnBusy},
		{"event-immutable-id", false, probeEventImmutableID},
		{"graph-organizer-field", false, probeOrganizerField},
		{"graph-transaction-id", false, probeTransactionID},
		{"graph-teams-meeting", false, probeTeamsMeeting},
		{"get-schedule", true, probeGetSchedule},
		{"calendar-preconditions", true, probeCalendarPreconditions},
		// Last: it rotates the refresh token in use.
		{"refresh-rotation", false, probeRefreshRotation},
	}
}

func main() {
	attendee := flag.String("attendee", "", "the only external address anything is sent to (required for send and invite probes)")
	out := flag.String("out", "internal/email/graph/testdata/spike/msa", "directory for redacted evidence and findings.json")
	only := flag.String("only", "", "comma-separated probe rows to run (default: all)")
	acct := flag.String("account-type", "msa", "label for the output: msa or work")
	list := flag.Bool("list", false, "print the probe rows and exit")
	flag.Parse()

	all := probes()
	if *list {
		for _, p := range all {
			fmt.Println(p.row)
		}
		return
	}
	if *acct != "msa" && *acct != "work" {
		fatalf("-account-type must be msa or work")
	}
	selected := all
	if *only != "" {
		want := map[string]bool{}
		for _, r := range strings.Split(*only, ",") {
			want[strings.TrimSpace(r)] = true
		}
		selected = nil
		for _, p := range all {
			if want[p.row] {
				selected = append(selected, p)
				delete(want, p.row)
			}
		}
		if len(want) > 0 {
			fatalf("unknown probe rows in -only: %v (see -list)", sortStrings(keys(want)))
		}
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fatalf("create %s: %v", *out, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	s := &spike{
		ctx: ctx, hc: &http.Client{Timeout: 60 * time.Second},
		acct: *acct, attendee: strings.TrimSpace(*attendee), out: *out,
		red: newRedactor(), folders: map[string]string{},
	}
	s.red.setAttendee(s.attendee)

	tok, err := deviceLogin(ctx, s.hc, baseScopes)
	if err != nil {
		fatalf("sign-in failed: %v", err)
	}
	s.tok = tok
	s.firstClaims = idClaims(tok.idToken)
	s.loadIdentity()

	var results []result
	for _, p := range selected {
		if ctx.Err() != nil {
			break
		}
		fmt.Fprintf(os.Stderr, "-> %s\n", p.row)
		results = append(results, s.run(p))
	}
	s.runCleanups()
	s.writeFindings(results)
	printTable(results)
}

// loadIdentity reads the account's own addresses and name so the redactor
// can recognise them in every later answer.
func (s *spike) loadIdentity() {
	g := s.call("GET", q("/me", "$select", "displayName,mail,userPrincipalName,givenName,surname"), nil)
	s.rec = nil
	mail, upn := gs(g.JSON, "mail"), gs(g.JSON, "userPrincipalName")
	s.red.addUser(mail)
	s.red.addUser(upn)
	for _, k := range []string{"displayName", "givenName", "surname"} {
		s.red.addName(gs(g.JSON, k))
	}
	for _, k := range []string{"name", "given_name", "family_name"} {
		s.red.addName(gs(s.firstClaims, k))
	}
	for _, k := range []string{"preferred_username", "email", "upn"} {
		s.red.addUser(gs(s.firstClaims, k))
	}
	s.meAddress = mail
	if s.meAddress == "" {
		s.meAddress = upn
	}
}

func (s *spike) run(p probe) (r result) {
	s.rec, s.notes = nil, map[string]any{}
	r.Row = p.row
	defer func() {
		if e := recover(); e != nil {
			r.Status, r.Observed = statusFail, fmt.Sprintf("probe panicked: %v", e)
		}
		r.Observed = s.red.Text(r.Observed)
		r.Evidence = s.writeEvidence(p.row, r)
	}()
	if p.needsAttendee && s.attendee == "" {
		return result{Row: p.row, Status: statusInfo, Observed: "skipped: -attendee not set"}
	}
	r.Status, r.Observed = p.fn(s)
	return r
}

func (s *spike) note(k string, v any) { s.notes[k] = v }

// later registers cleanup that must run even if a later probe fails.
func (s *spike) later(f func()) { s.cleanups = append(s.cleanups, f) }

func (s *spike) runCleanups() {
	// Cleanup must still run after Ctrl-C cancelled the run context.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s.ctx = ctx
	s.rec = nil
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		func() {
			defer func() { _ = recover() }()
			s.cleanups[i]()
		}()
	}
	s.cleanups = nil
}

func (s *spike) writeEvidence(row string, r result) string {
	doc := map[string]any{
		"row": row, "account_type": s.acct, "status": r.Status, "observed": r.Observed,
		"recorded_at": time.Now().UTC().Format(time.RFC3339),
		"notes":       s.notes, "exchanges": s.rec,
	}
	path := filepath.Join(s.out, row+".json")
	if err := s.writeJSON(path, doc); err != nil {
		fmt.Fprintf(os.Stderr, "write %s: %v\n", path, err)
		return ""
	}
	return path
}

// writeJSON round-trips the value through JSON so the redactor sees plain
// maps, redacts it, and writes it.
func (s *spike) writeJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var generic any
	if err := json.Unmarshal(b, &generic); err != nil {
		return err
	}
	b, err = json.MarshalIndent(s.red.Value(generic), "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func (s *spike) writeFindings(results []result) {
	doc := map[string]any{
		"account_type": s.acct, "client_id": clientID,
		"run_at": time.Now().UTC().Format(time.RFC3339), "results": results,
	}
	path := filepath.Join(s.out, "findings.json")
	if err := s.writeJSON(path, doc); err != nil {
		fmt.Fprintf(os.Stderr, "write %s: %v\n", path, err)
		return
	}
	fmt.Fprintf(os.Stderr, "\nwrote %s\n\n", path)
}

func printTable(results []result) {
	fmt.Println("| Row | Status | Observed | Evidence |")
	fmt.Println("| --- | --- | --- | --- |")
	for _, r := range results {
		obs := strings.ReplaceAll(strings.ReplaceAll(r.Observed, "|", `\|`), "\n", " ")
		fmt.Printf("| `%s` | %s | %s | %s |\n", r.Row, r.Status, obs, r.Evidence)
	}
}

func fatalf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "moose-graph-spike: "+format+"\n", a...)
	os.Exit(1)
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func sortStrings(s []string) []string { slices.Sort(s); return s }

func verdict(ok bool) string {
	if ok {
		return statusPass
	}
	return statusFail
}
