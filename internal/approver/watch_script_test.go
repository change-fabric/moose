package approver_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestApprovalWatchScript runs scripts/approval-watch against a real HTTP
// server and checks its output and exit code for an approval and a denial,
// and that it sleeps between polls instead of hammering the endpoint.
func TestApprovalWatchScript(t *testing.T) {
	for _, bin := range []string{"sh", "curl"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	h := newHarness(t)
	h.enroll()
	var polls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/state") {
			polls.Add(1)
		}
		h.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	run := func(id string) (*exec.Cmd, *bytes.Buffer) {
		cmd := exec.Command("sh", "../../scripts/approval-watch", srv.URL+"/approve/r/"+id, "30")
		cmd.Env = append(cmd.Environ(), "MOOSE_WATCH_INTERVAL=1")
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
	polls.Store(0)
	time.Sleep(2500 * time.Millisecond)
	if n := polls.Load(); n < 1 || n > 4 {
		t.Fatalf("watcher polled %d times in 2.5s at a 1s interval", n)
	}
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
