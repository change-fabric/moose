package approver_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestStateWaitHoldsPendingThenReturnsPending(t *testing.T) {
	h := newHarness(t)
	created := h.create(sendBody(work, sendOpts{}))
	start := time.Now()
	h.wantState("/approve/r/"+created.RequestID+"/state?wait=1", "pending")
	if el := time.Since(start); el < time.Second {
		t.Fatalf("wait=1 returned after %s, want at least 1s", el)
	}
}

func TestStateWaitIsCappedAt20Seconds(t *testing.T) {
	if testing.Short() {
		t.Skip("takes 20 seconds")
	}
	t.Parallel()
	h := newHarness(t)
	created := h.create(sendBody(work, sendOpts{}))
	start := time.Now()
	h.wantState("/approve/r/"+created.RequestID+"/state?wait=60", "pending")
	if el := time.Since(start); el < 20*time.Second || el > 22*time.Second {
		t.Fatalf("wait=60 returned after %s, want about 20s", el)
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
	if r := h.tap(denied.RequestID); r.Code != http.StatusOK {
		t.Fatalf("tap: %d %s", r.Code, r.Body)
	}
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
