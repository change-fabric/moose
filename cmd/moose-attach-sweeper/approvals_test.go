package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/approvalsweep"
)

type fixedApprovals struct{ rep approvalsweep.Report }

func (f fixedApprovals) Sweep(context.Context) (approvalsweep.Report, error) { return f.rep, nil }

// Every run prints the approvals metric line, so the alarm sees a closed,
// unapplied approval on the run that closed it.
func TestTheApprovalStepEmitsItsMetricLine(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	err = runApprovals(context.Background(), quiet(), fixedApprovals{approvalsweep.Report{Failed: 2, Errors: 1, Applied: 3}})
	os.Stdout = stdout
	w.Close()
	out, _ := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"Namespace":"Moose/Approvals"`, `"ApprovalsSweepFailed":2`, `"ApprovalsSweepErrors":1`, `"ApprovalsApplied":3`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("stdout lacks %s: %s", want, out)
		}
	}
}
