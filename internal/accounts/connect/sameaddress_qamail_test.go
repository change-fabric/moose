//go:build qamail

package connect_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/accountprov"
	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/view"
	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/sendflow"
	"github.com/change-fabric/moose/internal/email/sendflow/flowtest"
)

// This test runs the smtpimap provider against the QA Maddy stack
// (deploy/qa-mail), not Proton Bridge. Proton Bridge itself is untested here;
// the real Google-calendar-plus-Bridge case is blocked: awaiting Bridge setup.

const qaAlice, qaBob = "alice@qa.test", "bob@qa.test"

func qaEnv(t *testing.T, key string) string {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		t.Fatalf("%s is not set (run make qa-mail-test)", key)
	}
	return v
}

func qaRoots(t *testing.T) *x509.CertPool {
	t.Helper()
	path := qaEnv(t, "MOOSE_QAMAIL_CA")
	if !filepath.IsAbs(path) {
		dir, _ := os.Getwd()
		for {
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				break
			}
			if p := filepath.Dir(dir); p != dir {
				dir = p
				continue
			}
			t.Fatal("go.mod not found")
		}
		path = filepath.Join(dir, path)
	}
	pem, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		t.Fatal("CA file has no certificates")
	}
	return pool
}

type qaProviders struct{ src *accountprov.Source }

func (p qaProviders) Provider(ctx context.Context, a store.Account) (provider.Provider, error) {
	return p.src.Provider(ctx, a)
}

func TestSmtpImapAndCalendarOnlyShareAddress(t *testing.T) {
	host := os.Getenv("MOOSE_QAMAIL_ADDR")
	if host == "" {
		host = "maddy"
	}
	roots := qaRoots(t)
	alicePW, bobPW := qaEnv(t, "MOOSE_QAMAIL_ALICE_PASSWORD"), qaEnv(t, "MOOSE_QAMAIL_BOB_PASSWORD")

	r := newRigWith(t, true, func(d *connect.Deps) {
		d.SMTPIMAP = &connect.SMTPIMAPDeps{AllowedHost: func(h string) bool { return h == host }, RootCAs: roots}
		d.CalendarProfile = func(_ context.Context, ts oauth2.TokenSource) (connect.Profile, error) {
			tok, err := ts.Token()
			if err != nil {
				return connect.Profile{}, err
			}
			id := strings.ToLower(strings.TrimPrefix(tok.AccessToken, "at|"))
			return connect.Profile{Address: id, ProviderUID: id}, nil
		}
	})

	// Connect both rows at one address: a calendar-only Google row, then the
	// smtpimap row on the QA Maddy host.
	r.scope = scopes.GoogleCalendarEvents + " " + scopes.GoogleCalendarReadonly
	res, body, _ := r.connectCalendarOnly(qaAlice, nil)
	r.wantStatus(res, http.StatusSeeOther)
	_ = body
	res, body = r.post(connect.SMTPIMAPPath, url.Values{
		"address": {qaAlice}, "username": {qaAlice}, "password": {alicePW},
		"smtp_host": {host}, "smtp_port": {"587"}, "imap_host": {host}, "imap_port": {"993"},
	})
	r.wantStatus(res, http.StatusSeeOther)

	accts := r.accounts()
	if len(accts) != 2 {
		t.Fatalf("%d accounts persisted at one address, want 2 (%s)", len(accts), body)
	}
	var mailAcct, calAcct store.Account
	for _, a := range accts {
		if !strings.EqualFold(a.Address, qaAlice) {
			t.Fatalf("account %s has address %q", a.ID, a.Address)
		}
		switch a.Provider {
		case store.ProviderSMTPIMAP:
			mailAcct = a
		case store.ProviderGoogle:
			calAcct = a
		}
	}
	if mailAcct.ID == "" || calAcct.ID == "" {
		t.Fatalf("want one smtpimap and one google row, got %+v", accts)
	}

	// Nicknames are distinct.
	if mailAcct.Nickname == "" || calAcct.Nickname == "" || strings.EqualFold(mailAcct.Nickname, calAcct.Nickname) {
		t.Errorf("nicknames %q and %q are not distinct", mailAcct.Nickname, calAcct.Nickname)
	}

	// Mail tools see only the smtpimap row; calendar tools only the Google row.
	res, body = r.get(connect.APIPrefix + "accounts")
	r.wantStatus(res, http.StatusOK)
	var out connect.AccountsResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	var mailTools, calTools []string
	for _, a := range out.Accounts {
		for _, s := range a.Services {
			switch s {
			case store.ServiceMail:
				mailTools = append(mailTools, a.ID)
			case store.ServiceCalendar:
				calTools = append(calTools, a.ID)
			}
		}
	}
	if len(mailTools) != 1 || mailTools[0] != mailAcct.ID {
		t.Errorf("mail tools see %v, want only the smtpimap row %s", mailTools, mailAcct.ID)
	}
	if len(calTools) != 1 || calTools[0] != calAcct.ID {
		t.Errorf("calendar tools see %v, want only the Google row %s", calTools, calAcct.ID)
	}

	// A send from the smtpimap row approves and sends, over Maddy to bob.
	if err := r.st.UpdateAccount(context.Background(), owner, mailAcct.ID, store.AccountPatch{SendEnabled: store.Ptr(true)}); err != nil {
		t.Fatal(err)
	}
	mailAcct, err := r.st.GetAccount(context.Background(), owner, mailAcct.ID)
	if err != nil {
		t.Fatal(err)
	}
	ap := flowtest.New()
	src := &accountprov.Source{Store: r.st, Seal: r.seal, SMTPIMAPRootCAs: roots}
	svc := &sendflow.Service{Store: r.st, Seal: r.seal, Approver: ap, Providers: qaProviders{src},
		ReceiptKey: ap.PublicKeyPEM(), RPID: flowtest.RPID, Live: true}
	ctx := context.Background()
	subject := "same-address-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	raw, err := mailmsg.Build(mailmsg.Message{From: qaAlice, To: []string{qaBob}, Subject: subject, Body: "hello bob"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	prov, err := src.Provider(ctx, mailAcct)
	if err != nil {
		t.Fatal(err)
	}
	d, err := prov.CreateDraft(ctx, provider.DraftInput{Raw: raw})
	if err != nil {
		t.Fatalf("create draft over Maddy: %v", err)
	}
	reqOut, err := svc.RequestSend(ctx, sendflow.RequestIn{Account: mailAcct, FromAddress: mailAcct.Address, DraftIDs: []string{d.ID}})
	if err != nil || len(reqOut.Items) != 1 {
		t.Fatalf("RequestSend = %+v, %v", reqOut, err)
	}
	id := reqOut.Items[0].RequestID

	// The approval page warns about the Google row at the same address.
	pv := ap.Preview(id)
	if pv.Provider != store.ProviderSMTPIMAP {
		t.Errorf("preview provider = %q", pv.Provider)
	}
	ws := view.LookAlikes(view.Account{ID: mailAcct.ID, Nickname: pv.Nickname, Address: pv.FromAddress}, pv.Siblings)
	if len(ws) != 1 || ws[0].Nickname != calAcct.Nickname || ws[0].Provider != store.ProviderGoogle ||
		len(ws[0].Reasons) != 1 || ws[0].Reasons[0] != "same address, different account" {
		t.Fatalf("look-alike warnings = %+v, want one same-address warning naming the Google row", ws)
	}

	ap.Approve(id)
	sent, err := svc.Execute(ctx, id)
	if err != nil || sent.Status != store.SendSent {
		t.Fatalf("Execute = %+v, %v", sent, err)
	}

	ic, err := imapclient.DialTLS(host+":993", &imapclient.Options{TLSConfig: &tls.Config{RootCAs: roots, ServerName: host}})
	if err != nil {
		t.Fatal(err)
	}
	defer ic.Close()
	if err := ic.Login(qaBob, bobPW).Wait(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := ic.Select("INBOX", nil).Wait(); err != nil {
			t.Fatal(err)
		}
		found, err := ic.Search(&imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: "Subject", Value: subject}}}, nil).Wait()
		if err != nil {
			t.Fatal(err)
		}
		if len(found.AllSeqNums()) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("message %q never reached bob's INBOX", subject)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
