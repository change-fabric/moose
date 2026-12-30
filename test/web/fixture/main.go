// Command fixture serves a seeded moose stack for the browser tests: the
// moose-email accounts workspace and sign-in, and the moose-approver queue,
// approval pages and enrollment, on one origin, over sqlite and a local
// sealer, with fake provider adapters (no network). It exists only for
// test/web and the axe SPA run; it is never built into a release, and it holds
// a software passkey and control routes no deployment has.
//
//	fixture -listen 127.0.0.1:8101 -providers google
//	fixture -listen 127.0.0.1:8102 -providers google,microsoft -corpus large
//	fixture -listen 127.0.0.1:8103 -providers google,smtpimap
//	fixture -listen 127.0.0.1:8104 -providers google,proton
//
// -provider-listen 127.0.0.1:9101 also serves the fake providers over https
// with a self-signed certificate, on an origin of their own as real ones are.
//
// Control routes (all under /__fixture/, POST unless noted):
//
//	reset?providers=&corpus=&enrolled=   rebuild the stack from scratch
//	GET session                          set a signed-in workspace cookie
//	GET info                             what is seeded (JSON)
//	webauthn                             answer WebAuthn options with the passkey
//	advance?seconds=N                    move the stack's clock forward
//	request                              create a pending request now; "to" lists recipients, each a trust change
//	batch                                draft one message per subject (JSON key, subjects) from dana and request them as one batch
//	decide?id=&action=                   decide a request out of band
//	outcome?id=&state=&seq=&trust=       report a ledger outcome; trust is addr:result pairs, comma separated
//	calendar-check?answer=               how the calendar answers the read after a sign-in: refused, unavailable or empty
//	calendar-refused?id=                 mark an account's calendar as refused by the provider
//	oauth/next?provider=&address=&deny=  who the fake provider signs in as next, or that it declines
//	mail                                 draft a message (JSON account, to, subject, body) and request its send
//	send-status?id=                      run the status call that dispatches an approved send
//	attachment                           fetch an attachment by part id (JSON part_id, filename, mime, content); GET attachment/download/{id} is its link, 403 once expired
//	GET sent                             what the fake mailboxes delivered (JSON)
//	GET inbox?address=&subject=          a mailbox of the in-process mail server (google,smtpimap only)
//	GET oauth/{provider}/authorize, POST oauth/{provider}/token: the fake provider the connect flow uses
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	estore "github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/email/attach/attachtest"
)

// Server holds the current stack and swaps it on reset.
type Server struct {
	oauth  fakeProvider
	smtp   string // MOOSE_FIXTURE_SMTP, checked by checkSMTP
	origin string
	auth   authOrigins
	commit string
	mu     sync.RWMutex
	attMu  sync.Mutex
	att    *attachtest.Mem
	cur    *stack
}

func (f *Server) stack() *stack {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.cur
}

func (f *Server) reset(o Options) error {
	next, err := newStack(o, f.origin, f.auth)
	if err != nil {
		return err
	}
	next.provs.relay = f.smtp
	f.mu.Lock()
	old := f.cur
	f.cur = next
	f.mu.Unlock()
	if old != nil {
		old.Close()
	}
	return nil
}

func boolParam(v string, def bool) bool {
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

// Handler serves the stack and the control routes.
func (f *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /__fixture/reset", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		o := Options{Providers: q.Get("providers"), Corpus: q.Get("corpus"), Enrolled: boolParam(q.Get("enrolled"), true)}
		if err := f.reset(o); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.writeInfo(w)
	})
	f.oauth.routes(mux)
	f.sendRoutes(mux)
	f.attachRoutes(mux)
	mux.HandleFunc("GET /__fixture/info", func(w http.ResponseWriter, _ *http.Request) { f.writeInfo(w) })
	mux.HandleFunc("GET /__fixture/session", func(w http.ResponseWriter, r *http.Request) {
		s := f.stack()
		if _, err := s.guard.Start(w, r, owner); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/webauthn", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		out, err := f.stack().assert(body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	})
	mux.HandleFunc("POST /__fixture/advance", func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(r.URL.Query().Get("seconds"))
		if err != nil {
			http.Error(w, "seconds", http.StatusBadRequest)
			return
		}
		f.stack().clk.off.Add(int64(time.Duration(n) * time.Second))
		f.writeInfo(w)
	})
	mux.HandleFunc("POST /__fixture/calendar-check", func(w http.ResponseWriter, r *http.Request) {
		f.stack().calCheck.Store(r.URL.Query().Get("answer"))
		w.WriteHeader(http.StatusNoContent)
	})
	// What a calendar call that Google refuses leaves on the account.
	mux.HandleFunc("POST /__fixture/calendar-refused", func(w http.ResponseWriter, r *http.Request) {
		st := f.stack().emailSt
		a, err := st.GetAccount(r.Context(), owner, r.URL.Query().Get("id"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		estore.MarkServiceFailing(r.Context(), st, a, estore.ServiceCalendar, estore.FailAuth)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/request", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Key, Account, Subject, Body string
			To                          []string
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s := f.stack()
		from := map[string]who{"dana": dana, "studio": studio, "light": light, "ink": ink}[in.Account]
		if from.ID == "" {
			from = dana
		}
		res, err := s.createMail(mailSpec{Key: in.Key, From: from, To: in.To, Subject: in.Subject, Body: in.Body + "\n"})
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.pending[in.Key] = res.RequestID
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(res)
	})
	mux.HandleFunc("POST /__fixture/batch", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Key      string
			Subjects []string
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil || in.Key == "" || len(in.Subjects) == 0 {
			http.Error(w, "key and subjects", http.StatusBadRequest)
			return
		}
		b, items, err := f.stack().createBatch(dana, in.Key, in.Subjects)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		out := struct {
			ID    string   `json:"id"`
			Items []string `json:"items"`
		}{ID: b.RequestID}
		for _, it := range items {
			out.Items = append(out.Items, it.RequestID)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("POST /__fixture/decide", func(w http.ResponseWriter, r *http.Request) {
		s := f.stack()
		id, action := r.URL.Query().Get("id"), r.URL.Query().Get("action")
		req, err := s.apprSt.GetRequest(r.Context(), id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		if err := s.decide(id, req.PayloadSHA256, action, req.AccountID); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/outcome", func(w http.ResponseWriter, r *http.Request) {
		s := f.stack()
		q := r.URL.Query()
		seq, _ := strconv.ParseInt(q.Get("seq"), 10, 64)
		body := outcomeBody(q.Get("state"), seq)
		for _, pair := range strings.Split(q.Get("trust"), ",") {
			if a, res, ok := strings.Cut(pair, ":"); ok {
				body.Trust = append(body.Trust, api.TrustResult{AddressSHA256: estore.AddressSHA256(a), Result: res})
			}
		}
		if _, err := s.client.PushOutcome(r.Context(), q.Get("id"), body); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/__fixture/") {
			http.NotFound(w, r)
			return
		}
		f.stack().handler.ServeHTTP(w, r)
	})
	return mux
}

func (f *Server) writeInfo(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(f.stack().info(f.commit))
}

// checkOrigin refuses any origin but a local one. The fixture holds a
// software passkey and unauthenticated control routes, so it must never be
// served where a real browser or real account could reach it.
func checkOrigin(origin string) error {
	u, err := url.Parse(origin)
	if err != nil {
		return err
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".test") {
		return nil
	}
	return fmt.Errorf("fixture: origin %q is not local (localhost, a loopback address, *.localhost or *.test)", origin)
}

// serveProviders starts the fake providers over https on addr and points the
// stacks built after it at them.
func (f *Server) serveProviders(addr string) (*httptest.Server, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	mux := http.NewServeMux()
	f.oauth.routes(mux)
	srv := httptest.NewUnstartedServer(mux)
	_ = srv.Listener.Close()
	srv.Listener = ln
	srv.StartTLS()
	f.auth = providerOrigins(port)
	return srv, nil
}

func main() {
	listen := flag.String("listen", "127.0.0.1:8101", "address to serve on")
	originFlag := flag.String("origin", "", "public origin; default http://localhost:<port>")
	providers := flag.String("providers", "google", "google, google,microsoft, google,smtpimap or google,proton")
	corpus := flag.String("corpus", "small", "small, large or empty")
	providerListen := flag.String("provider-listen", "", "address for the fake providers' own https origins; default: the stack's origin")
	flag.Parse()
	_, port, err := net.SplitHostPort(*listen)
	if err != nil {
		log.Fatal(err)
	}
	origin := *originFlag
	if origin == "" {
		origin = "http://localhost:" + port
	}
	if err := checkOrigin(origin); err != nil {
		log.Fatal(err)
	}
	smtpAddr := os.Getenv("MOOSE_FIXTURE_SMTP")
	if smtpAddr != "" {
		if err := checkSMTP(smtpAddr); err != nil {
			log.Fatal(err)
		}
	}
	f := &Server{origin: origin, commit: os.Getenv("MOOSE_FIXTURE_COMMIT"), smtp: smtpAddr}
	if *providerListen != "" {
		// The provider server lives as long as the process.
		if _, err := f.serveProviders(*providerListen); err != nil {
			log.Fatal(err)
		}
	}
	if err := f.reset(Options{Providers: *providers, Corpus: *corpus, Enrolled: true}); err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(os.Stderr, "fixture serving %s (providers %s, corpus %s)\n", origin, *providers, *corpus)
	srv := &http.Server{Addr: *listen, Handler: f.Handler(), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
