package main

import (
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	apstore "github.com/change-fabric/moose/internal/approver/store"
)

// The approval step applies approvals no agent came back for, which needs the
// receipt still valid. A tick starts within one interval of the approval and
// the steps before it may take most of the 300 s timeout, so the interval plus
// the timeout must stay under the receipt lifetime.
func TestTheScheduleRunsWellInsideTheReceiptLifetime(t *testing.T) {
	raw, err := os.ReadFile(tfFile)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`schedule_expression = "rate\((\d+) minutes?\)"`).FindSubmatch(raw)
	if m == nil {
		t.Fatalf("no rate(N minutes) schedule in %s", tfFile)
	}
	n, _ := strconv.Atoi(string(m[1]))
	interval := time.Duration(n) * time.Minute
	tm := regexp.MustCompile(`(?m)^\s*timeout\s*=\s*(\d+)`).FindSubmatch(raw)
	if tm == nil {
		t.Fatalf("no sweeper timeout in %s", tfFile)
	}
	secs, _ := strconv.Atoi(string(tm[1]))
	if worst := interval + time.Duration(secs)*time.Second; worst >= apstore.ReceiptLifetime {
		t.Fatalf("interval %v + timeout %ds = %v, not under the %v receipt lifetime", interval, secs, worst, apstore.ReceiptLifetime)
	}
}
