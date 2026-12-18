package view_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/store"
	"github.com/change-fabric/moose/internal/approver/view"
)

var update = flag.Bool("update", false, "rewrite the golden ApprovalView fixtures in testdata/views")

var now = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// fake is the Source of a case: requests by id and their sealed previews.
type fake struct {
	reqs     map[string]store.Request
	previews map[string][]byte
}

func newFake() *fake { return &fake{reqs: map[string]store.Request{}, previews: map[string][]byte{}} }

func (f *fake) Fresh(_ context.Context, id string, _ time.Time) (store.Request, error) {
	r, ok := f.reqs[id]
	if !ok {
		return store.Request{}, store.ErrNotFound
	}
	return r, nil
}

func (f *fake) Hydrate(_ context.Context, r store.Request) (store.Request, error) { return r, nil }

func (f *fake) Preview(_ context.Context, r store.Request) ([]byte, error) {
	p, ok := f.previews[r.ID]
	if !ok {
		return nil, store.ErrNotFound
	}
	return p, nil
}

type acct struct {
	ID, Nick, Addr, Display, Color, Pattern string
}

var (
	work     = acct{"acc_work", "Work", "alice@example.com", "Alice Doe", "#4269B1", "solid"}
	personal = acct{"acc_home", "Home", "alice.doe@gmail.example", "", "#B34456", "stripes"}
	outlook  = acct{"acc_ms", "Contoso", "alice@contoso.example", "Alice Doe", "#287F79", "dots"}
)

type mailOpts struct {
	Draft         string
	To, Cc, Bcc   []string
	Subject, Body string
	Siblings      []api.Sibling
	Last          *api.LastSent
	Semantic      bool
	Flags         []api.SoftFlag
	Trust         []api.TrustChange
	// LogoSHA256 goes with Logo: the view compares pictures by digest, not by id.
	Logo, LogoSHA256 string
}

func (f *fake) add(id, kind string, a acct, payload any, pv api.Preview, status string) store.Request {
	raw, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	canon, err := api.Canonical(raw)
	if err != nil {
		panic(err)
	}
	r := store.Request{
		ID: id, Owner: "pat", Kind: kind, AccountID: a.ID, FromAddress: a.Addr, PayloadSHA256: api.SHA256(canon),
		Payload: canon, Status: status, Created: now.Add(-10 * time.Minute), Expires: now.Add(time.Hour),
	}
	f.reqs[id] = r
	pv.AccountID, pv.Nickname, pv.FromAddress, pv.DisplayName, pv.Color, pv.Pattern = a.ID, a.Nick, a.Addr, a.Display, a.Color, a.Pattern
	raw, _ = json.Marshal(pv)
	f.previews[id] = raw
	return r
}

func (f *fake) mail(id string, a acct, o mailOpts) store.Request {
	if o.Draft == "" {
		o.Draft = id
	}
	if len(o.To) == 0 {
		o.To = []string{"bob@elsewhere.example"}
	}
	if o.Subject == "" {
		o.Subject = "Friday"
	}
	if o.Body == "" {
		o.Body = "Hello Bob,\n\nSee you Friday.\n"
	}
	if o.Flags == nil {
		o.Flags = []api.SoftFlag{{Flag: "new_recipient", Address: o.To[0]}}
	}
	if o.Trust == nil {
		o.Trust = []api.TrustChange{}
	}
	all := append(append(append([]string{}, o.To...), o.Cc...), o.Bcc...)
	return f.add(id, api.KindEmailSend, a, api.EmailSendPayload{
		Owner: "pat", AccountID: a.ID, FromAddress: a.Addr, DraftID: o.Draft, RFC822SHA256: sum(o.Draft + o.Body),
		Recipients: all, SoftFlags: o.Flags, TrustChanges: o.Trust,
	}, api.Preview{
		Siblings: o.Siblings, LastSent: o.Last, SemanticMatch: o.Semantic, Logo: o.Logo, LogoSHA256: o.LogoSHA256,
		Message: &api.Message{From: a.Addr, To: o.To, Cc: o.Cc, Bcc: o.Bcc, Subject: o.Subject, Body: o.Body},
	}, store.StatusPending)
}

func calEvent(title, desc string, attendees ...string) *api.CalEvent {
	e := &api.CalEvent{
		Title: title, Description: desc, Location: "Room 4",
		Start:     api.CalTime{DateTime: "2026-03-04T09:00:00+01:00", Zone: "Europe/Berlin"},
		End:       api.CalTime{DateTime: "2026-03-04T10:00:00+01:00", Zone: "Europe/Berlin"},
		Attendees: []api.CalAttendee{},
	}
	for _, a := range attendees {
		e.Attendees = append(e.Attendees, api.CalAttendee{Email: a, External: !strings.HasSuffix(a, "@example.com")})
	}
	return e
}

type goldenCase struct {
	name  string
	build func(f *fake) store.Request
}

func cases() []goldenCase {
	return []goldenCase{
		{"mail-single", func(f *fake) store.Request {
			return f.mail("apr_single", work, mailOpts{Last: &api.LastSent{At: now.Add(-3 * time.Hour), Recipients: 2}})
		}},
		{"mail-cc-bcc", func(f *fake) store.Request {
			return f.mail("apr_ccbcc", work, mailOpts{
				To: []string{"Bob <bob@elsewhere.example>"}, Cc: []string{"carol@example.com"}, Bcc: []string{"dave@other.example"},
				Flags: []api.SoftFlag{{Flag: "new_recipient", Address: "bob@elsewhere.example"}, {Flag: "bcc", Address: "dave@other.example"}, {Flag: "external_domain", Address: "dave@other.example"}},
			})
		}},
		{"mail-long-body", func(f *fake) store.Request {
			return f.mail("apr_long", work, mailOpts{Body: strings.Repeat("A long line of the message body, repeated to test scrolling.\n", 80) + "END-OF-BODY\n"})
		}},
		{"mail-script-body", func(f *fake) store.Request {
			return f.mail("apr_script", work, mailOpts{Subject: `<b>Invoice</b> & "terms"`, Body: "<script>alert(1)</script>\n<img src=x onerror=alert(2)>\n"})
		}},
		{"mail-semantic", func(f *fake) store.Request {
			return f.mail("apr_semantic", outlook, mailOpts{Semantic: true, To: []string{"bob@contoso.example"}})
		}},
		{"color-near-white", func(f *fake) store.Request {
			a := work
			a.Color, a.Pattern = "#FAFAFA", "dots"
			return f.mail("apr_white", a, mailOpts{})
		}},
		{"color-near-black", func(f *fake) store.Request {
			a := work
			a.Color, a.Pattern = "#0A0A0A", "stripes"
			return f.mail("apr_black", a, mailOpts{})
		}},
		// The account has a logo, but beside a look-alike address it is left out.
		{"lookalike-ack", func(f *fake) store.Request {
			return f.mail("apr_lookalike", work, mailOpts{Logo: "logo1", LogoSHA256: sum("pic"), Siblings: []api.Sibling{
				{AccountID: "s1", Nickname: "Typo", Address: "alice@exarnple.com", DisplayName: "Other"},
				{AccountID: "s2", Nickname: "Namesake", Address: "totally.different@elsewhere.example", DisplayName: "Alice Doe"},
			}})
		}},
		// Another of the owner's accounts shares only the display name and wears
		// another picture: the warning stays and so does the logo.
		{"namesake-logo", func(f *fake) store.Request {
			return f.mail("apr_namesake", work, mailOpts{Logo: "logo1", LogoSHA256: sum("pic"), Siblings: []api.Sibling{
				{AccountID: "s2", Nickname: "Namesake", Address: "totally.different@elsewhere.example", DisplayName: "Alice Doe", HasLogo: true, LogoSHA256: sum("other pic")},
			}})
		}},
		{"calendar-invite", func(f *fake) store.Request {
			ev := calEvent("Kickoff", "Agenda:\n- scope\n- dates", "alice@example.com", "bob@elsewhere.example")
			p := api.CalendarInvitePayload{
				Owner: "pat", AccountID: work.ID, FromAddress: work.Addr, Operation: api.CalOpCreate, OrganizerRole: api.CalRoleOrganizer,
				Target: api.CalTarget{CalendarID: "cal-primary"}, Proposed: ev, SnapshotSHA256: sum("snap"),
			}
			p.Recipients = api.RecipientsFor(work.Addr, api.CalOpCreate, nil, ev)
			return f.add("apr_cal", api.KindCalendarInvite, work, p, api.Preview{Action: "Invite"}, store.StatusPending)
		}},
		{"enable-send", func(f *fake) store.Request {
			return f.add("apr_enable", api.KindAccountSendEnable, personal,
				api.SendEnablePayload{Owner: "pat", AccountID: personal.ID, FromAddress: personal.Addr}, api.Preview{Action: "Enable sending"}, store.StatusPending)
		}},
		{"trust-contact", func(f *fake) store.Request {
			return f.add("apr_trust", api.KindContactTrustBatch, work,
				api.ContactTrustPayload{Owner: "pat", AccountID: work.ID, Changes: []api.TrustChange{{Address: "bob@elsewhere.example", To: "trusted"}}},
				api.Preview{Action: "Trust contacts"}, store.StatusPending)
		}},
		{"dashboard-session", func(f *fake) store.Request {
			return f.add("apr_dash", api.KindDashboardSession, acct{},
				api.DashboardSessionPayload{Owner: "pat", ClientID: "moose-dashboard", ClientName: "moose dashboard", RedirectURIHost: "moose.example.org", TxnHash: sum("txn")},
				api.Preview{}, store.StatusPending)
		}},
		{"batch", func(f *fake) store.Request {
			var items []api.BatchItem
			for _, d := range []string{"one", "two"} {
				c := f.mail("apr_batch_"+d, work, mailOpts{Draft: d, Body: "Body of " + d + "\n", To: []string{d + "@elsewhere.example"}})
				items = append(items, api.BatchItem{RequestID: c.ID, PayloadSHA256: c.PayloadSHA256})
			}
			return f.add("apr_batch", api.KindEmailSendBatch, work,
				api.BatchPayload{Owner: "pat", AccountID: work.ID, FromAddress: work.Addr, Items: items}, api.Preview{}, store.StatusPending)
		}},
		{"expired", func(f *fake) store.Request {
			r := f.mail("apr_expired", work, mailOpts{})
			r.Status = store.StatusExpired
			f.reqs[r.ID] = r
			return r
		}},
		{"denied", func(f *fake) store.Request {
			r := f.mail("apr_denied", work, mailOpts{})
			r.Status = store.StatusDenied
			f.reqs[r.ID] = r
			return r
		}},
		{"preview-unavailable", func(f *fake) store.Request {
			r := f.mail("apr_gone", work, mailOpts{})
			delete(f.previews, r.ID)
			return r
		}},
	}
}

func build(t *testing.T, c goldenCase) *view.ApprovalView {
	t.Helper()
	f := newFake()
	req := c.build(f)
	v, err := view.Build(context.Background(), f, req, now)
	if err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	return v
}

func render(t *testing.T, v *view.ApprovalView) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestApprovalViewGolden pins the ApprovalView JSON the Go pages and the React
// workspace both read. The files in testdata/views are the contract: the React
// tests load the same ones. Regenerate with -update and review the diff.
func TestApprovalViewGolden(t *testing.T) {
	dir := filepath.Join("..", "testdata", "views")
	want := map[string]bool{}
	for _, c := range append(cases(), goldenCase{name: "not-found"}) {
		want[c.name+".json"] = true
		v := view.NotFound()
		if c.build != nil {
			v = build(t, c)
		}
		got := render(t, v)
		path := filepath.Join(dir, c.name+".json")
		if *update {
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		wantBytes, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s: %v (run with -update)", c.name, err)
			continue
		}
		if !bytes.Equal(got, wantBytes) {
			t.Errorf("%s differs from its golden file; run with -update and review the diff\n got: %s", c.name, got)
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !want[e.Name()] && !*update {
			t.Errorf("testdata/views/%s has no case that produces it", e.Name())
		}
	}
}

// Every golden file is a valid view of the current version, and a view that is
// not pending carries nothing to decide on.
func TestGoldenViewsAreWellFormed(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("..", "testdata", "views"))
	if err != nil || len(entries) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join("..", "testdata", "views", e.Name()))
		var v view.ApprovalView
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&v); err != nil {
			t.Errorf("%s: %v", e.Name(), err)
			continue
		}
		if v.Version != view.Version {
			t.Errorf("%s: version %d", e.Name(), v.Version)
		}
		if v.State != view.StatePending && (v.From != nil || v.Mail != nil || v.Items != nil || v.Calendar != nil) {
			t.Errorf("%s: a %s view carries content", e.Name(), v.State)
		}
		if v.State == view.StatePending && v.PayloadSHA256 == "" {
			t.Errorf("%s: a pending view has no payload_sha256 to echo", e.Name())
		}
	}
}

// A dashboard sign-in is approved on its own page only (A14).
func TestDashboardSessionIsNotForTheWorkspace(t *testing.T) {
	for _, c := range cases() {
		v := build(t, c)
		if want := c.name != "dashboard-session"; v.Workspace != want {
			t.Errorf("%s: workspace = %v, want %v", c.name, v.Workspace, want)
		}
	}
}

// Only a look-alike warning needs an acknowledgment (A11), and the view names
// the verb of each kind.
func TestViewSignalsAndVerbs(t *testing.T) {
	verbs := map[string]string{
		"mail-single": "Approve & send", "calendar-invite": "Approve event", "enable-send": "Enable sending",
		"trust-contact": "Trust contact", "batch": "Approve & send", "dashboard-session": "Approve sign-in",
	}
	for _, c := range cases() {
		v := build(t, c)
		if want := c.name == "lookalike-ack" || c.name == "namesake-logo"; v.RequiresAck != want || (len(v.Warnings) > 0) != want {
			t.Errorf("%s: requires_ack = %v with %d warnings", c.name, v.RequiresAck, len(v.Warnings))
		}
		if want, ok := verbs[c.name]; ok && v.Verb != want {
			t.Errorf("%s: verb = %q, want %q", c.name, v.Verb, want)
		}
	}
}

// The banner names the account's logo unless it could vouch for the wrong
// account. Beside an address that looks like this one, or the same address on
// another account, the address has to speak for itself. Beside an account that
// only shares the display name (the owner's own accounts, in the owner's name)
// the logo tells the two apart, unless that account wears the same picture or
// one moose could not compare. The warning stays either way.
func TestViewNamesTheLogoUnlessItCouldVouchForALookAlike(t *testing.T) {
	const pic, otherPic = "sha-ours", "sha-theirs"
	sameName := func(s api.Sibling) api.Sibling {
		s.AccountID, s.Nickname, s.Address, s.DisplayName = "acc_ms2", "Contoso 2", "alice@fabrikam.example", "Alice Doe"
		return s
	}
	for name, c := range map[string]struct {
		siblings []api.Sibling
		digest   string
		want     string
		warned   bool
	}{
		"alone":          {nil, pic, "logo1", false},
		"unlike sibling": {[]api.Sibling{{AccountID: "acc_ms", Nickname: "Shop", Address: "orders@shop.example"}}, pic, "logo1", false},

		"similar address":   {[]api.Sibling{{AccountID: "acc_two", Nickname: "Other", Address: "alice@exampel.com"}}, pic, "", true},
		"look-alike glyphs": {[]api.Sibling{{AccountID: "acc_two", Nickname: "Other", Address: "a1ice@example.com"}}, pic, "", true},
		"same address":      {[]api.Sibling{{AccountID: "acc_cal", Nickname: "Calendar", Address: "alice@example.com", Provider: "google"}}, pic, "", true},
		"similar address and same name, another picture": {[]api.Sibling{{AccountID: "acc_two", Nickname: "Other", Address: "a1ice@example.com", DisplayName: "Alice Doe", HasLogo: true, LogoSHA256: otherPic}}, pic, "", true},

		"same name, no logo there":          {[]api.Sibling{sameName(api.Sibling{})}, pic, "logo1", true},
		"same name, another picture":        {[]api.Sibling{sameName(api.Sibling{HasLogo: true, LogoSHA256: otherPic})}, pic, "logo1", true},
		"same name, the same picture":       {[]api.Sibling{sameName(api.Sibling{HasLogo: true, LogoSHA256: pic})}, pic, "", true},
		"same name, a picture not compared": {[]api.Sibling{sameName(api.Sibling{HasLogo: true})}, pic, "", true},
		"same name, ours not compared":      {[]api.Sibling{sameName(api.Sibling{})}, "", "", true},
		"same name twice, one with the same picture": {[]api.Sibling{
			sameName(api.Sibling{HasLogo: true, LogoSHA256: otherPic}),
			{AccountID: "acc_ms3", Nickname: "Contoso 3", Address: "alice@northwind.example", DisplayName: "alice  DOE", HasLogo: true, LogoSHA256: pic},
		}, pic, "", true},
	} {
		f := newFake()
		r := f.mail("apr_logo", work, mailOpts{Siblings: c.siblings})
		var pv api.Preview
		if err := json.Unmarshal(f.previews[r.ID], &pv); err != nil {
			t.Fatal(err)
		}
		pv.Logo, pv.LogoSHA256 = "logo1", c.digest
		f.previews[r.ID], _ = json.Marshal(pv)
		v, err := view.Build(context.Background(), f, r, now)
		if err != nil {
			t.Fatal(err)
		}
		if v.From.Logo != c.want || (len(v.Warnings) > 0) != c.warned || v.RequiresAck != c.warned {
			t.Errorf("%s: logo %q with %d warnings (ack %v), want %q warned %v", name, v.From.Logo, len(v.Warnings), v.RequiresAck, c.want, c.warned)
		}
	}
}

// Message text is data: the view keeps it verbatim and a renderer escapes it.
// The JSON encoding escapes markup characters too, so a view pasted into a
// page cannot open a tag.
func TestViewKeepsUntrustedTextVerbatimAndEncodesItSafely(t *testing.T) {
	for _, c := range cases() {
		if c.name != "mail-script-body" {
			continue
		}
		v := build(t, c)
		if !strings.Contains(v.Mail.Body, "<script>alert(1)</script>") {
			t.Fatalf("body = %q", v.Mail.Body)
		}
		if strings.Contains(string(render(t, v)), "<script>") {
			t.Error("the JSON carries a literal <script> tag")
		}
	}
}

func TestApprovedSendTellsTheOwnerToSayDoneButOtherKindsKeepTheStateText(t *testing.T) {
	for name, tc := range map[string]struct {
		kind, status string
		sendMessage  bool
	}{
		"an approved send":       {api.KindEmailSend, store.StatusApproved, true},
		"an approved send batch": {api.KindEmailSendBatch, store.StatusApproved, true},
		"a denied send":          {api.KindEmailSend, store.StatusDenied, false},
		"an approved enable":     {api.KindAccountSendEnable, store.StatusApproved, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			r := f.mail("apr_x", work, mailOpts{})
			r.Kind, r.Status = tc.kind, tc.status
			f.reqs[r.ID] = r
			v, err := view.Build(context.Background(), f, r, now)
			if err != nil {
				t.Fatal(err)
			}
			if got := v.Message == "Approved. It sends on its own; you do not need to return to your chat."; got != tc.sendMessage {
				t.Fatalf("message = %q, say-done = %v, want %v", v.Message, got, tc.sendMessage)
			}
			if v.Message == "" {
				t.Fatal("a decided request must still carry a message")
			}
		})
	}
}
