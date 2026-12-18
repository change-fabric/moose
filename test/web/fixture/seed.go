package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/envelope"
	"github.com/change-fabric/moose/internal/accounts/logo"
	"github.com/change-fabric/moose/internal/accounts/scopes"
	estore "github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/store"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/smtpimap"
)

const (
	msWorkUID     = "11111111-aaaa-bbbb-cccc-222222222222.33333333-dddd-eeee-ffff-444444444444"
	msPersonalUID = scopes.MicrosoftPersonalTenant + ".55555555-6666-7777-8888-999999999999"
	longAddress   = "a.very.long.mailbox.name.that.keeps.going@subdomain.department.long-company-name-holdings.example.org"
)

var epoch = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// fixtureAccounts are the connected accounts: one for each state the accounts
// workspace draws, with a custom near-white and near-black color and a very
// long address. Microsoft accounts exist only on a microsoft.enabled stack.
func fixtureAccounts(ms bool) []estore.Account {
	calFull := scopes.Required(scopes.Google, scopes.Calendar, "")
	calPart := calFull[:1]
	mail := []string{connect.ScopeReadonly, connect.ScopeCompose}
	grant := func(sc []string) map[string]estore.ServiceGrant {
		return map[string]estore.ServiceGrant{
			estore.ServiceMail:     {Scopes: mail, GrantedAt: epoch},
			estore.ServiceCalendar: {Scopes: sc, GrantedAt: epoch},
		}
	}
	last := epoch.Add(26 * time.Hour)
	at := func(m int) time.Time { return epoch.Add(time.Duration(m) * time.Minute) }
	out := []estore.Account{
		{ID: "acct-sending", Address: "dana@gmail.example", Nickname: "dana", DisplayName: "Dana Whitfield", Color: "#4269b1", Pattern: "solid",
			SendEnabled: true, IsDefault: true, LastSyncAt: &last, Created: epoch, Scopes: append(append([]string{}, mail...), calFull...), Services: grant(calFull)},
		{ID: "acct-custom", Address: "studio@whitfield.example", Nickname: "studio", DisplayName: "Whitfield Studio", Color: "#3a6ea5", Pattern: "dots", Created: at(1)},
		{ID: "acct-reauth", Address: "bookings@whitfield.example", Nickname: "bookings", Color: "#b34456", Pattern: "diagonal",
			Status: estore.StatusNeedsReauth, LastError: "invalid_grant", Created: at(2)},
		{ID: "acct-nocompose", Address: "old@whitfield.example", Nickname: "old", Color: "#287f79", Pattern: "crosshatch", Scopes: []string{connect.ScopeReadonly}, Created: at(3)},
		{ID: "acct-partial-cal", Address: "cal@whitfield.example", Nickname: "cal", Color: "#a77c28", Pattern: "solid",
			Services: grant(calPart), Scopes: append(append([]string{}, mail...), calPart...), Created: at(4)},
		{ID: "acct-gone", Address: "hello@old-shop.example", Nickname: "shop", Color: "#64748b", Pattern: "dots", Status: estore.StatusDisconnected, Created: at(5)},
		{ID: "acct-light", Address: "light@whitfield.example", Nickname: "light", Color: "#f7f7f2", Pattern: "diagonal", Created: at(8)},
		{ID: "acct-ink", Address: "ink@whitfield.example", Nickname: "ink", Color: "#0c0c10", Pattern: "crosshatch", Created: at(9)},
		{ID: "acct-long", Address: longAddress, Nickname: "long", Color: "#8253a6", Pattern: "dots", SendEnabled: true, Created: at(10)},
	}
	if ms {
		out = append(out,
			estore.Account{ID: "acct-ms-work", Address: "pat@contoso.example", Nickname: "contoso", Provider: estore.ProviderMicrosoft, ProviderUID: msWorkUID,
				Color: "#b8638d", Pattern: "diagonal", Caps: provider.Capabilities{ReadOnly: true}, Scopes: []string{"Mail.ReadWrite"}, Created: at(6)},
			estore.Account{ID: "acct-ms-personal", Address: "pat@outlook.example", Nickname: "outlook", Provider: estore.ProviderMicrosoft, ProviderUID: msPersonalUID,
				Color: "#2f8f5b", Pattern: "crosshatch", SendEnabled: true, Scopes: []string{"Mail.ReadWrite", "Mail.Send"}, Created: at(7)},
		)
	}
	for i := range out {
		a := &out[i]
		a.Owner = owner
		if a.Provider == "" {
			a.Provider = estore.ProviderGoogle
		}
		if a.ProviderUID == "" {
			a.ProviderUID = a.Address
		}
		if a.Status == "" {
			a.Status = estore.StatusOK
		}
		a.HourlyCap = estore.DefaultHourlyCap
		a.RefreshToken = []byte("sealed")
		if a.Scopes == nil {
			a.Scopes = mail
		}
	}
	return out
}

// The two mailboxes the in-process mail server holds. Alice is a connected
// account; Bob is the recipient the tests read from, and an address the connect
// form can add.
const (
	aliceAddress = "alice@qa.test"
	bobAddress   = "bob@qa.test"
)

var smtpUsers = map[string]string{aliceAddress: "alice-fixture-password", bobAddress: "bob-fixture-password"}

// smtpAccount is the connected SMTP and IMAP account, with its login sealed the
// way a connect form seals it.
func (s *stack) smtpAccount(ctx context.Context) (estore.Account, error) {
	const id = "acct-smtpimap"
	blob, err := s.mail.Credential(aliceAddress).Marshal()
	if err != nil {
		return estore.Account{}, err
	}
	sealed, err := s.seal.Seal(ctx, blob, envelope.Context{Owner: owner, AccountID: id})
	if err != nil {
		return estore.Account{}, err
	}
	p, err := smtpimap.New(s.mail.Config(aliceAddress))
	if err != nil {
		return estore.Account{}, err
	}
	return estore.Account{
		Owner: owner, ID: id, Provider: estore.ProviderSMTPIMAP, ProviderUID: aliceAddress, Address: aliceAddress, Nickname: "alice",
		DisplayName: "Alice QA", Color: "#2f8f5b", Pattern: "dots", Status: estore.StatusOK, SendEnabled: true, HourlyCap: estore.DefaultHourlyCap,
		RefreshToken: sealed, Caps: p.Capabilities(), Scopes: []string{}, Created: epoch.Add(11 * time.Minute),
	}, nil
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// who is an account as the approver's preview describes it.
type who struct {
	ID, Nick, Addr, Display, Color, Pattern string
}

func (w who) sib() api.Sibling {
	return api.Sibling{AccountID: w.ID, Nickname: w.Nick, Address: w.Addr, DisplayName: w.Display}
}

var (
	dana   = who{"acct-sending", "dana", "dana@gmail.example", "Dana Whitfield", "#4269b1", "solid"}
	studio = who{"acct-custom", "studio", "studio@whitfield.example", "Whitfield Studio", "#3a6ea5", "dots"}
	light  = who{"acct-light", "light", "light@whitfield.example", "", "#f7f7f2", "diagonal"}
	ink    = who{"acct-ink", "ink", "ink@whitfield.example", "", "#0c0c10", "crosshatch"}
	long   = who{"acct-long", "long", longAddress, "", "#8253a6", "dots"}
	msw    = who{"acct-ms-personal", "outlook", "pat@outlook.example", "Pat Taylor", "#2f8f5b", "crosshatch"}
)

// seedLogos gives three accounts a logo: pale ink on the near-white account and
// dark ink on the near-black one, the two that contrast could lose, and one
// beside the very long address.
func (s *stack) seedLogos(ctx context.Context) error {
	for id, ink := range map[string]color.Color{"acct-light": color.White, "acct-ink": color.Black, "acct-long": color.NRGBA{0x2f, 0x8f, 0x5b, 0xff}} {
		// A ring on transparency.
		m := image.NewNRGBA(image.Rect(0, 0, 256, 256))
		for y := range 256 {
			for x := range 256 {
				if d := (x-128)*(x-128) + (y-128)*(y-128); d > 60*60 && d < 110*110 {
					m.Set(x, y, ink)
				}
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, m); err != nil {
			return err
		}
		stored, err := logo.Normalize(buf.Bytes())
		if err != nil {
			return err
		}
		if err := s.emailSt.SetAccountLogo(ctx, owner, id, stored); err != nil {
			return fmt.Errorf("logo %s: %w", id, err)
		}
	}
	return nil
}

// logoOf is what moose-email puts in a preview: the account's logo id now.
func (s *stack) logoOf(id string) string {
	a, err := s.emailSt.GetAccount(context.Background(), owner, id)
	if err != nil {
		return ""
	}
	return a.LogoID
}

type mailSpec struct {
	Key      string
	From     who
	To       []string
	Cc, Bcc  []string
	Subject  string
	Body     string
	Siblings []api.Sibling
	Semantic bool
	Sent     int
}

func (s *stack) createMail(m mailSpec) (api.CreateResponse, error) {
	if len(m.To) == 0 {
		m.To = []string{"bob@elsewhere.example"}
	}
	recips := append(append(append([]string{}, m.To...), m.Cc...), m.Bcc...)
	on := true
	payload, _ := json.Marshal(api.EmailSendPayload{
		Owner: owner, AccountID: m.From.ID, FromAddress: m.From.Addr, DraftID: "draft-" + m.Key, RFC822SHA256: sum(m.Key + m.Body),
		Recipients: recips, SoftFlags: []api.SoftFlag{{Flag: "new_recipient", Address: m.To[0]}},
		TrustChanges: trustAll(m.To),
	})
	preview, _ := json.Marshal(api.Preview{
		AccountID: m.From.ID, Nickname: m.From.Nick, FromAddress: m.From.Addr, DisplayName: m.From.Display, Color: m.From.Color, Pattern: m.From.Pattern, Logo: s.logoOf(m.From.ID),
		AccountStatus: "ok", SendEnabled: &on, Siblings: m.Siblings, SemanticMatch: m.Semantic, HourlyCap: 10, SentThisHour: m.Sent,
		Message: &api.Message{From: m.From.Addr, To: m.To, Cc: m.Cc, Bcc: m.Bcc, Subject: m.Subject, Body: m.Body},
	})
	r, _, err := s.client.Create(context.Background(), api.CreateBody{IdempotencyKey: "fx-" + m.Key, Kind: api.KindEmailSend, Payload: payload, Preview: preview})
	return r, err
}

// createBatch drafts one message per subject from the account and asks to send
// them as one batch. It returns the batch and its messages, in order.
func (s *stack) createBatch(from who, key string, subjects []string) (api.CreateResponse, []api.CreateResponse, error) {
	p := api.BatchPayload{Owner: owner, AccountID: from.ID, FromAddress: from.Addr}
	var items []api.CreateResponse
	for i, sub := range subjects {
		r, err := s.createMail(mailSpec{Key: fmt.Sprintf("%s-%d", key, i+1), From: from, Subject: sub, Body: "Body of " + sub + ".\n"})
		if err != nil {
			return api.CreateResponse{}, nil, err
		}
		items = append(items, r)
		p.Items = append(p.Items, api.BatchItem{RequestID: r.RequestID, PayloadSHA256: r.PayloadSHA256})
	}
	on := true
	payload, _ := json.Marshal(p)
	preview, _ := json.Marshal(api.Preview{AccountID: from.ID, Nickname: from.Nick, FromAddress: from.Addr, DisplayName: from.Display, Color: from.Color, Pattern: from.Pattern,
		Logo: s.logoOf(from.ID), AccountStatus: "ok", SendEnabled: &on, HourlyCap: 10})
	b, _, err := s.client.Create(context.Background(), api.CreateBody{IdempotencyKey: "fx-" + key, Kind: api.KindEmailSendBatch, Payload: payload, Preview: preview})
	return b, items, err
}

func (s *stack) createEnable(from who, key string) (api.CreateResponse, error) {
	payload, _ := json.Marshal(api.SendEnablePayload{Owner: owner, AccountID: from.ID, FromAddress: from.Addr})
	preview, _ := json.Marshal(api.Preview{Action: "Enable sending", AccountID: from.ID, Nickname: from.Nick, FromAddress: from.Addr, DisplayName: from.Display, Color: from.Color, Pattern: from.Pattern, Logo: s.logoOf(from.ID)})
	r, _, err := s.client.Create(context.Background(), api.CreateBody{IdempotencyKey: "fx-" + key, Kind: api.KindAccountSendEnable, Payload: payload, Preview: preview})
	return r, err
}

func (s *stack) createInvite(from who, key, title, desc string, attendees ...string) (api.CreateResponse, error) {
	ev := &api.CalEvent{
		Title: title, Description: desc, Location: "Room 4, 12 Quay Street",
		Start:     api.CalTime{DateTime: "2026-12-14T09:00:00+01:00", Zone: "Europe/Berlin"},
		End:       api.CalTime{DateTime: "2026-12-14T10:00:00+01:00", Zone: "Europe/Berlin"},
		Attendees: []api.CalAttendee{},
	}
	for _, a := range attendees {
		ev.Attendees = append(ev.Attendees, api.CalAttendee{Email: a, External: !strings.HasSuffix(a, "@whitfield.example")})
	}
	p := api.CalendarInvitePayload{
		Owner: owner, AccountID: from.ID, FromAddress: from.Addr, Operation: api.CalOpCreate, OrganizerRole: api.CalRoleOrganizer,
		Target: api.CalTarget{CalendarID: "cal-primary"}, Proposed: ev, SnapshotSHA256: sum("snap-" + key),
	}
	p.Recipients = api.RecipientsFor(from.Addr, api.CalOpCreate, nil, ev)
	payload, _ := json.Marshal(p)
	yes := true
	preview, _ := json.Marshal(api.Preview{
		AccountID: from.ID, Nickname: from.Nick, FromAddress: from.Addr, DisplayName: from.Display, Color: from.Color, Pattern: from.Pattern, Logo: s.logoOf(from.ID),
		AccountStatus: "ok", InviteEnabled: &yes, CalendarGranted: &yes,
	})
	r, _, err := s.client.Create(context.Background(), api.CreateBody{IdempotencyKey: "fx-" + key, Kind: api.KindCalendarInvite, Payload: payload, Preview: preview})
	return r, err
}

// ---- seeding ----

func (s *stack) seed() error {
	ctx := context.Background()
	for _, a := range fixtureAccounts(s.opts.Providers == "google,microsoft") {
		if err := s.emailSt.CreateAccount(ctx, a); err != nil {
			return fmt.Errorf("account %s: %w", a.ID, err)
		}
	}
	if err := s.seedLogos(ctx); err != nil {
		return err
	}
	if s.mail != nil {
		a, err := s.smtpAccount(ctx)
		if err != nil {
			return err
		}
		if err := s.emailSt.CreateAccount(ctx, a); err != nil {
			return fmt.Errorf("account %s: %w", a.ID, err)
		}
	}
	if s.opts.Enrolled {
		if err := s.enrollPasskey(); err != nil {
			return err
		}
	} else {
		tok := store.NewToken()
		if err := s.apprSt.CreateEnrollToken(ctx, store.EnrollToken{Hash: store.Hash(tok), Owner: owner, Expires: s.clk.Now().Add(24 * time.Hour)}); err != nil {
			return err
		}
		s.enroll = s.origin + "/approve/register/" + tok
	}
	if s.opts.Corpus == "empty" {
		return nil
	}
	if !s.opts.Enrolled {
		return fmt.Errorf("a seeded corpus needs the software passkey (enrolled)")
	}
	if err := s.seedHistory(); err != nil {
		return fmt.Errorf("history: %w", err)
	}
	return s.seedPending()
}

const lookalike = "alice@exarnple.com"

func (s *stack) seedPending() error {
	ms := s.opts.Providers == "google,microsoft"
	put := func(name string, r api.CreateResponse, err error) error {
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		s.mu.Lock()
		s.pending[name] = r.RequestID
		s.mu.Unlock()
		return nil
	}
	// Created oldest first so the newest sits at the top of the queue.
	steps := []struct {
		name string
		mk   func() (api.CreateResponse, error)
	}{
		{"enable-studio", func() (api.CreateResponse, error) { return s.createEnable(studio, "enable-studio") }},
		{"mail-light", func() (api.CreateResponse, error) {
			return s.createMail(mailSpec{Key: "light", From: light, Subject: "Pale on pale", Body: "A near-white account color.\n"})
		}},
		{"mail-ink", func() (api.CreateResponse, error) {
			return s.createMail(mailSpec{Key: "ink", From: ink, Subject: "Dark on dark", Body: "A near-black account color.\n"})
		}},
		{"mail-long", func() (api.CreateResponse, error) {
			return s.createMail(mailSpec{Key: "long", From: long, To: []string{"someone.with.a.fairly.long.address@another-quite-long-domain-name.example.net"},
				Subject: "A long sender address", Body: "The sender address is long enough to wrap on a phone.\n"})
		}},
		{"invite-dana", func() (api.CreateResponse, error) {
			return s.createInvite(dana, "invite", "Quarterly planning", "Agenda:\n1. Numbers\n2. Hiring\n3. Roadmap\n", "dana@gmail.example", "carol@elsewhere.example")
		}},
		{"mail-lookalike", func() (api.CreateResponse, error) {
			return s.createMail(mailSpec{Key: "lookalike", From: dana, Subject: "Wire details", Body: "Please confirm the account number.\n",
				Siblings: []api.Sibling{{AccountID: "acct-typo", Nickname: "Typo", Address: "dana@gmai1.example", DisplayName: "Dana"}}})
		}},
		{"mail-cc", func() (api.CreateResponse, error) {
			return s.createMail(mailSpec{Key: "cc", From: studio, To: []string{"client@customer.example"}, Cc: []string{"partner@customer.example"}, Bcc: []string{"archive@whitfield.example"},
				Subject: "Proposal with all recipients", Body: strings.Repeat("A paragraph of the proposal that is long enough to scroll the detail pane.\n\n", 30) + "END-OF-PROPOSAL\n"})
		}},
		{"mail-studio-2", func() (api.CreateResponse, error) {
			return s.createMail(mailSpec{Key: "studio-2", From: studio, To: []string{"press@outlet.example"}, Subject: "Press kit", Body: "The press kit is attached to the shared folder.\n"})
		}},
		{"mail-dana-2", func() (api.CreateResponse, error) {
			return s.createMail(mailSpec{Key: "dana-2", From: dana, To: []string{"lena@elsewhere.example"}, Subject: "Notes from Tuesday", Body: "Here are the notes, in short.\n"})
		}},
		{"mail-dana-1", func() (api.CreateResponse, error) {
			return s.createMail(mailSpec{Key: "dana-1", From: dana, To: []string{"bob@elsewhere.example"}, Subject: "Friday lunch", Body: "Hello Bob,\n\nSee you Friday at noon.\n", Sent: 9})
		}},
	}
	if ms {
		steps = append(steps, struct {
			name string
			mk   func() (api.CreateResponse, error)
		}{"mail-ms", func() (api.CreateResponse, error) {
			return s.createMail(mailSpec{Key: "ms", From: msw, To: []string{"team@contoso.example"}, Subject: "From Outlook", Body: "Sent from a Microsoft account.\n", Semantic: true})
		}})
	}
	for _, st := range steps {
		r, err := st.mk()
		if err := put(st.name, r, err); err != nil {
			return err
		}
		s.clk.off.Add(int64(time.Second)) // distinct created times
	}
	return nil
}

// seedHistory decides requests in the past, so History has a spread of dates
// and outcomes. Small is a screenful; large is 600 items over 80 days.
func (s *stack) seedHistory() error {
	n := 14
	if s.opts.Corpus == "large" {
		n = 600
	}
	subjects := []string{"Invoice reminder", "Quarterly numbers", "Team offsite plan", "Contract renewal", "Meeting notes", "Welcome aboard", "Reference request", "Travel itinerary", "Design review", "Standup summary"}
	froms := []who{dana, studio, light, ink, long}
	if s.opts.Providers == "google,microsoft" {
		froms = append(froms, msw)
	}
	now := s.clk.off.Load()
	defer s.clk.off.Store(now)
	for i := 0; i < n; i++ {
		// Oldest first, so ids sort with time.
		age := time.Duration(n-i) * 80 * 24 * time.Hour / time.Duration(n)
		s.clk.off.Store(now - int64(age))
		f := froms[i%len(froms)]
		subj := fmt.Sprintf("%s %d", subjects[i%len(subjects)], i)
		body := fmt.Sprintf("Hello,\n\nThis is the kept body of message %d about the %s. Running late, running behind and runs fine.\n", i, strings.ToLower(subjects[i%len(subjects)]))
		to := []string{fmt.Sprintf("person%d@elsewhere.example", i%37)}
		switch i {
		case 0:
			subj, body, to = "Budget approval", "Please approve the budget for the quarter. The accountant will review the numbers.\n", []string{"finance@elsewhere.example"}
		case 1:
			subj, body = "Quarterly invoice", "Attached is the quarterly invoice from the auditors.\n"
		}
		r, err := s.createMail(mailSpec{Key: fmt.Sprintf("h%d", i), From: f, To: to, Subject: subj, Body: body})
		if err != nil {
			return err
		}
		action := "approve"
		if i%7 == 3 {
			action = "deny"
		}
		if err := s.decide(r.RequestID, r.PayloadSHA256, action, f.ID); err != nil {
			return err
		}
		if action == "approve" {
			state := []string{"sent", "sent", "failed", "", "sent", "uncertain"}[i%6]
			if state != "" {
				if _, err := s.client.PushOutcome(context.Background(), r.RequestID, api.OutcomeBody{State: state, Seq: 1, Reason: map[string]string{"failed": "provider_rejected", "uncertain": "timeout"}[state]}); err != nil {
					return fmt.Errorf("outcome %s: %w", state, err)
				}
			}
		}
		s.mu.Lock()
		s.history++
		s.mu.Unlock()
	}
	return nil
}

func trustAll(to []string) []api.TrustChange {
	var out []api.TrustChange
	for _, a := range to {
		out = append(out, api.TrustChange{Address: a, To: "trusted"})
	}
	return out
}
