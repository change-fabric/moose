package gateway

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"time"
)

type svcStatus struct {
	Active  int64 `json:"active"`
	Max     int   `json:"max"`
	Refused int64 `json:"refused"`
}

// Status is the local /healthz body. It holds no secrets and no content.
type Status struct {
	BridgeReachable bool      `json:"bridge_reachable"`
	BridgeState     string    `json:"bridge_state"`
	IMAP            svcStatus `json:"imap"`
	SMTP            svcStatus `json:"smtp"`
	PeersDenied     int64     `json:"peers_denied"`
}

// Status probes Bridge (IMAP greeting) and reports counts.
func (g *Gateway) Status(ctx context.Context) Status {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	st := g.probe(ctx, g.imap)
	return Status{
		BridgeReachable: st == stateOK,
		BridgeState:     string(st),
		IMAP:            svcStatus{g.imap.active.Load(), cap(g.imap.sem), g.imap.refused.Load()},
		SMTP:            svcStatus{g.smtp.active.Load(), cap(g.smtp.sem), g.smtp.refused.Load()},
		PeersDenied:     g.deniedN.Load(),
	}
}

// StatusHandler serves /healthz. It always answers 200 so a signed-out Bridge
// does not restart the container; the body says what is wrong.
func (g *Gateway) StatusHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.Status(r.Context()))
	})
	return mux
}

// LoopbackAddr reports whether addr binds only to a loopback IP.
func LoopbackAddr(addr string) bool {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
