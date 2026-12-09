package approver_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/approver/pages"
)

// runWatch runs scripts/approval-watch against a stub that always answers
// with status, body and, when set, Retry-After. It returns when each request
// started, the script's output and when the script started.
func runWatch(t *testing.T, env []string, limit string, status int, body, retryAfter string) ([]time.Time, string, time.Time) {
	t.Helper()
	for _, bin := range []string{"sh", "curl"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	var mu sync.Mutex
	var starts []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		starts = append(starts, time.Now())
		mu.Unlock()
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	cmd := exec.Command("sh", "../../scripts/approval-watch", srv.URL+"/approve/r/apr_x", limit)
	cmd.Env = append(os.Environ(), env...)
	start := time.Now()
	out, _ := cmd.Output()
	mu.Lock()
	defer mu.Unlock()
	return append([]time.Time(nil), starts...), strings.TrimSpace(string(out)), start
}

// wantGaps fails unless there are at least two requests and every gap
// between them is at least min.
func wantGaps(t *testing.T, starts []time.Time, out string, min time.Duration) {
	t.Helper()
	if out != "timeout" || len(starts) < 2 {
		t.Fatalf("output %q with %d requests, want timeout after at least 2", out, len(starts))
	}
	for i := 1; i < len(starts); i++ {
		if d := starts[i].Sub(starts[i-1]); d < min {
			t.Fatalf("request %d came %s after the last, want at least %s", i+1, d, min)
		}
	}
}

const pendingBody = `{"state":"pending"}`

// TestApprovalWatchDefaultIntervalMatchesRetryAfter runs the script with the
// interval empty or junk against a stub that sends no Retry-After, so the
// default sets the pace: requests are StateRetryAfter apart.
func TestApprovalWatchDefaultIntervalMatchesRetryAfter(t *testing.T) {
	every := time.Duration(pages.StateRetryAfter) * time.Second
	for _, env := range [][]string{{"MOOSE_WATCH_INTERVAL="}, {"MOOSE_WATCH_INTERVAL=abc"}, {"MOOSE_WATCH_INTERVAL=0"}} {
		t.Run(env[0], func(t *testing.T) {
			t.Parallel()
			starts, out, _ := runWatch(t, env, strconv.Itoa(2*pages.StateRetryAfter+2), http.StatusOK, pendingBody, "")
			wantGaps(t, starts, out, every-500*time.Millisecond)
		})
	}
}

// TestApprovalWatchHonorsRetryAfter checks a pending answer's Retry-After
// sets the pace over a 1 s interval.
func TestApprovalWatchHonorsRetryAfter(t *testing.T) {
	for _, ra := range []int{2, pages.StateRetryAfter} {
		t.Run(strconv.Itoa(ra), func(t *testing.T) {
			t.Parallel()
			starts, out, _ := runWatch(t, []string{"MOOSE_WATCH_INTERVAL=1"}, strconv.Itoa(2*ra+2), http.StatusOK, pendingBody, strconv.Itoa(ra))
			min := time.Duration(ra) * time.Second
			if ra == pages.StateRetryAfter {
				min -= 500 * time.Millisecond
			}
			wantGaps(t, starts, out, min)
		})
	}
}

// TestApprovalWatchBacksOffOnErrors checks a 500 or 429 is an error even when
// its body says pending, so its short Retry-After never beats the interval.
func TestApprovalWatchBacksOffOnErrors(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusTooManyRequests} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			starts, out, _ := runWatch(t, []string{"MOOSE_WATCH_INTERVAL=3"}, "8", status, pendingBody, "1")
			wantGaps(t, starts, out, 3*time.Second)
		})
	}
}

// TestApprovalWatchStopsAtMaxSeconds keeps a stub pending and checks no
// request starts after max_seconds, with a short Retry-After and with one
// longer than the time left.
func TestApprovalWatchStopsAtMaxSeconds(t *testing.T) {
	for _, ra := range []string{"1", "60"} {
		t.Run("retry-after="+ra, func(t *testing.T) {
			t.Parallel()
			starts, out, start := runWatch(t, nil, "3", http.StatusOK, pendingBody, ra)
			if out != "timeout" || time.Since(start) > 5*time.Second {
				t.Fatalf("output %q after %s, want timeout at about 3s", out, time.Since(start))
			}
			if len(starts) == 0 {
				t.Fatal("no request made")
			}
			for _, at := range starts {
				if d := at.Sub(start); d > 3200*time.Millisecond {
					t.Fatalf("a request started %s in, past the 3s max_seconds", d)
				}
			}
		})
	}
}

// TestApprovalWatchScript runs scripts/approval-watch against a real HTTP
// server and checks its output and exit code for an approval and a denial.
func TestApprovalWatchScript(t *testing.T) {
	for _, bin := range []string{"sh", "curl"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	h := newHarness(t)
	h.enroll()
	srv := httptest.NewServer(h.handler)
	t.Cleanup(srv.Close)

	run := func(id string) (*exec.Cmd, *bytes.Buffer) {
		cmd := exec.Command("sh", "../../scripts/approval-watch", srv.URL+"/approve/r/"+id, "30")
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		return cmd, &out
	}
	exitCode := func(err error) int {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0
	}

	sent := h.create(sendBody(work, sendOpts{}))
	cmd, out := run(sent.RequestID)
	h.approveSend(sent.RequestID)
	if code := exitCode(cmd.Wait()); code != 0 || strings.TrimSpace(out.String()) != "approved" {
		t.Fatalf("approve: exit %d, output %q", code, out.String())
	}

	denied := h.create(enableBody(work, "k-deny"))
	cmd, out = run(denied.RequestID)
	if r := h.decide(denied.RequestID, "deny"); r.Code != http.StatusOK {
		t.Fatalf("deny: %d %s", r.Code, r.Body)
	}
	if code := exitCode(cmd.Wait()); code != 3 || strings.TrimSpace(out.String()) != "denied" {
		t.Fatalf("deny: exit %d, output %q", code, out.String())
	}

	cmd, out = run("apr_unknown")
	if code := exitCode(cmd.Wait()); code != 2 || strings.TrimSpace(out.String()) != "not_found" {
		t.Fatalf("unknown: exit %d, output %q", code, out.String())
	}
}
