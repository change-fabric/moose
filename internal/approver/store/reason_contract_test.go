package store_test

import (
	"testing"

	"github.com/change-fabric/moose/internal/approver/store"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

// moose-email reports waiting_for_enable as an early refusal; the approver must
// read the same string, and treat it as one that clears on its own.
func TestWaitingForEnableReasonMatchesMooseEmail(t *testing.T) {
	if store.ReasonWaitingForEnable != sendflow.ReasonWaitingForEnable {
		t.Fatalf("approver reads %q, moose-email reports %q", store.ReasonWaitingForEnable, sendflow.ReasonWaitingForEnable)
	}
	if !store.RetryableRefusal(sendflow.ReasonWaitingForEnable) {
		t.Fatal("a send waiting for its enable is still sendable")
	}
}
