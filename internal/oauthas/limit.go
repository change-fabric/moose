package oauthas

import (
	"net"
	"net/http"
	"sync"
	"time"
)

// Limits bound how often anonymous traffic can reach the endpoints that write
// something before anyone has signed in: starting a sign-in (which creates an
// approval request) and registering a client. Each is a fixed window counted
// per client IP and in total. The counters live in this process, so with
// several Lambda instances the effective bound is per instance; the API
// stage throttle and the approver's open sign-in caps bound the rest.
type Limits struct {
	Window         time.Duration
	SignInPerIP    int
	SignInTotal    int
	RegisterPerIP  int
	RegisterTotal  int
	RegisterWindow time.Duration
}

// DefaultLimits are generous for one owner and a handful of applications.
var DefaultLimits = Limits{
	Window: 10 * time.Minute, SignInPerIP: 10, SignInTotal: 60,
	RegisterWindow: time.Hour, RegisterPerIP: 10, RegisterTotal: 100,
}

// maxKeys caps the per-IP map; past it every new IP is refused until the
// window turns over, so the map cannot grow without bound.
const maxKeys = 10_000

type window struct {
	mu      sync.Mutex
	size    time.Duration
	perKey  int
	total   int
	start   time.Time
	counts  map[string]int
	overall int
}

func newWindow(size time.Duration, perKey, total int) *window {
	return &window{size: size, perKey: perKey, total: total, counts: map[string]int{}}
}

// allow counts one hit for key at now and reports whether it is within both
// limits. A refused hit is not counted.
func (l *window) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.start) >= l.size || now.Before(l.start) {
		l.start, l.overall, l.counts = now, 0, map[string]int{}
	}
	n, seen := l.counts[key]
	if l.overall >= l.total || n >= l.perKey || (!seen && len(l.counts) >= maxKeys) {
		return false
	}
	l.counts[key] = n + 1
	l.overall++
	return true
}

// clientIP is the caller's address. Behind API Gateway the Lambda adapter sets
// RemoteAddr from the request context's source IP, which the caller cannot
// forge with a header.
func clientIP(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return h
	}
	return r.RemoteAddr
}
