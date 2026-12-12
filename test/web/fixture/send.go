package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/mail"
	"sort"
	"sync"

	"github.com/change-fabric/moose/internal/accounts/accountprov"
	"github.com/change-fabric/moose/internal/email/fake"
	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/sendflow"
	"github.com/change-fabric/moose/internal/email/smtpimap"

	estore "github.com/change-fabric/moose/internal/accounts/store"
)

// fakeProviders gives every account an in-memory provider. It is the send
// engine's only Providers, so no fixture send can reach a real mailbox.
type fakeProviders struct {
	mu sync.Mutex
	m  map[string]*fake.Provider
	// relay, when set, is the local SMTP server every delivered message is
	// also handed to (checkSMTP has passed it).
	relay string
	log   *slog.Logger
	// smtp builds the provider of an smtpimap account over the in-process mail
	// servers; nil on a stack that has none.
	smtp *accountprov.Source
}

func (p *fakeProviders) Provider(ctx context.Context, a estore.Account) (provider.Provider, error) {
	if a.Provider == estore.ProviderSMTPIMAP && p.smtp != nil {
		return p.smtp.Provider(ctx, a)
	}
	if p.relay != "" {
		return relayProvider{Provider: p.of(a.ID), addr: p.relay, log: p.log}, nil
	}
	return p.of(a.ID), nil
}

func (p *fakeProviders) of(accountID string) *fake.Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		p.m = map[string]*fake.Provider{}
	}
	if p.m[accountID] == nil {
		p.m[accountID] = fake.New()
	}
	return p.m[accountID]
}

// sentMail is one delivered message, as GET /__fixture/sent lists it.
type sentMail struct {
	AccountID string   `json:"account_id"`
	From      string   `json:"from"`
	To        []string `json:"to"`
	Subject   string   `json:"subject"`
}

func (p *fakeProviders) sent() []sentMail {
	p.mu.Lock()
	ids := make([]string, 0, len(p.m))
	for id := range p.m {
		ids = append(ids, id)
	}
	p.mu.Unlock()
	sort.Strings(ids)
	out := []sentMail{}
	for _, id := range ids {
		for _, s := range p.of(id).SentMessages() {
			m := sentMail{AccountID: id}
			if msg, err := mail.ReadMessage(bytes.NewReader(s.Raw)); err == nil {
				m.From, m.Subject = msg.Header.Get("From"), msg.Header.Get("Subject")
				if to, err := msg.Header.AddressList("To"); err == nil {
					for _, a := range to {
						m.To = append(m.To, a.Address)
					}
				}
			}
			out = append(out, m)
		}
	}
	return out
}

// inboxMail is one message a mailbox search found.
type inboxMail struct {
	From    string `json:"from"`
	Subject string `json:"subject"`
}

// mailIn is the body of POST /__fixture/mail.
type mailIn struct {
	Account string   `json:"account"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	Body    string   `json:"body"`
}

// sendRoutes drive the real send engine: mail drafts a message in the
// account's fake mailbox and requests its send (it then waits in the queue
// for a passkey decision), send-status runs the status call that dispatches an
// approved send, and sent lists what the fake mailboxes delivered.
func (f *Server) sendRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /__fixture/mail", func(w http.ResponseWriter, r *http.Request) {
		s := f.stack()
		var in mailIn
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a, err := s.emailSt.GetAccount(r.Context(), owner, in.Account)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		raw, err := mailmsg.Build(mailmsg.Message{From: a.Address, To: in.To, Subject: in.Subject, Body: in.Body}, s.clk.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		prov, err := s.provs.Provider(r.Context(), a)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		d, err := prov.CreateDraft(r.Context(), provider.DraftInput{Raw: raw})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out, err := s.send.RequestSend(r.Context(), sendflow.RequestIn{Account: a, FromAddress: a.Address, DraftIDs: []string{d.ID}})
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("POST /__fixture/send-status", func(w http.ResponseWriter, r *http.Request) {
		out, err := f.stack().send.Status(r.Context(), owner, r.URL.Query().Get("id"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, out)
	})
	// inbox searches one of the in-process mailboxes by subject, over IMAP with
	// the mailbox's own login, so a test sees what a recipient would.
	mux.HandleFunc("GET /__fixture/inbox", func(w http.ResponseWriter, r *http.Request) {
		s := f.stack()
		if s.mail == nil {
			http.Error(w, "this stack has no in-process mail server", http.StatusNotFound)
			return
		}
		addr := r.URL.Query().Get("address")
		if _, ok := smtpUsers[addr]; !ok {
			http.Error(w, "unknown mailbox", http.StatusNotFound)
			return
		}
		p, err := smtpimap.New(s.mail.Config(addr))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		res, err := p.Search(r.Context(), provider.Query{Subject: r.URL.Query().Get("subject"), Limit: 20})
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		out := []inboxMail{}
		for _, m := range res.Messages {
			out = append(out, inboxMail{From: m.From.Email, Subject: m.Subject})
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /__fixture/sent", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, f.stack().provs.sent())
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
