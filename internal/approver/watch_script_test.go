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
	"sync/atomic"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/approver/pages"
)

// runWatch runs scripts/approval-watch against a stub that always answers
// with status, body and, when set, Retry-After. It returns the stub's poll
// count, the script's output and how long it ran.
func runWatch(t *testing.T, env []string, limit string, status int, body, retryAfter string) (int64, string, time.Duration) {
	t.Helper()
	for _, bin := range []string{"sh", "curl"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	var polls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls.Add(1)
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
	return polls.Load(), strings.TrimSpace(string(out)), time.Since(start)
}

const pendingBody = `{"state":"pending"}`

// TestApprovalWatchDefaultIntervalMatchesRetryAfter runs the script with the
// interval unset (and set to junk) against a stub that sends no Retry-After:
// in a 7 s budget it polls at about 0 s and 5 s, where a 1 s
// interval would poll about 7 times.
func TestApprovalWatchDefaultIntervalMatchesRetryAfter(t *testing.T) {
	if pages.StateRetryAfter != 5 {
		t.Fatalf("update this test's budget for StateRetryAfter %d", pages.StateRetryAfter)
	}
	for _, env := range [][]string{{"MOOSE_WATCH_INTERVAL="}, {"MOOSE_WATCH_INTERVAL=abc"}, {"MOOSE_WATCH_INTERVAL=0"}} {
		t.Run(env[0], func(t *testing.T) {
			t.Parallel()
			n, out, _ := runWatch(t, env, "7", http.StatusOK, pendingBody, "")
			if n < 2 || n > 3 || out != "timeout" {
				t.Fatalf("polls = %d, output %q, want 2 or 3 polls then timeout", n, out)
			}
		})
	}
}

// TestApprovalWatchHonorsRetryAfter checks a pending answer's Retry-After
// beats the configured interval.
func TestApprovalWatchHonorsRetryAfter(t *testing.T) {
	t.Parallel()
	n, out, _ := runWatch(t, []string{"MOOSE_WATCH_INTERVAL=1"}, "3", http.StatusOK, pendingBody, "3")
	if n > 2 || out != "timeout" {
		t.Fatalf("polls = %d, output %q, want at most 2 polls then timeout", n, out)
	}
}

// TestApprovalWatchBacksOffOnErrors checks a 500 or 429 never polls faster
// than the interval, even when it carries a shorter Retry-After.
func TestApprovalWatchBacksOffOnErrors(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusTooManyRequests} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			n, out, _ := runWatch(t, []string{"MOOSE_WATCH_INTERVAL=3"}, "5", status, `{"error":"internal"}`, "1")
			if n < 2 || n > 3 || out != "timeout" {
				t.Fatalf("polls = %d, output %q, want 2 or 3 polls then timeout", n, out)
			}
		})
	}
}

// TestApprovalWatchStopsAtMaxSeconds keeps a stub pending with a 1 s
// Retry-After and checks no request starts after max_seconds, and a long
// Retry-After is cut to the time left.
func TestApprovalWatchStopsAtMaxSeconds(t *testing.T) {
	for _, bin := range []string{"sh", "curl"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	for _, ra := range []string{"1", "60"} {
		t.Run("retry-after="+ra, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var starts []time.Time
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				starts = append(starts, time.Now())
				mu.Unlock()
				w.Header().Set("Retry-After", ra)
				_, _ = w.Write([]byte(pendingBody))
			}))
			t.Cleanup(srv.Close)
			start := time.Now()
			out, _ := exec.Command("sh", "../../scripts/approval-watch", srv.URL+"/approve/r/apr_x", "3").Output()
			el := time.Since(start)
			if strings.TrimSpace(string(out)) != "timeout" || el > 5*time.Second {
				t.Fatalf("output %q after %s, want timeout at about 3s", out, el)
			}
			mu.Lock()
			defer mu.Unlock()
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
