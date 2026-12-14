package connect_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/connect"
)

func protonEntry(t *testing.T, r *rig) connect.Entry {
	t.Helper()
	_, body := r.get("/connect/api/accounts")
	var list connect.AccountsResponse
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	for _, e := range list.Catalog {
		if e.ID == connect.ProviderProton {
			return e
		}
	}
	t.Fatalf("catalog has no proton row: %s", body)
	return connect.Entry{}
}

// TestProtonDisabledHidesRow: with email.proton.enabled off, Proton is a
// coming-soon row that claims nothing.
func TestProtonDisabledHidesRow(t *testing.T) {
	e := protonEntry(t, newRig(t))
	if e.Availability != connect.ComingSoon || e.Capabilities.Read || e.Capabilities.Send != connect.SendUnsupported || len(e.States) != 0 {
		t.Fatalf("proton row with the flag off = %+v", e)
	}
}

// TestProtonEnabledActivatesRow: with the flag on, the row is active, reads
// and sends by approval, and the OAuth start route still refuses it (it is a
// credentials provider whose form is a later change).
func TestProtonEnabledActivatesRow(t *testing.T) {
	r := newRigWith(t, true, func(d *connect.Deps) { d.Proton = true })
	e := protonEntry(t, r)
	if e.Availability != connect.Active || e.Label != "Proton Mail" || !e.Capabilities.Read || e.Capabilities.Send != connect.SendApproval || e.Capabilities.Calendar {
		t.Fatalf("proton row with the flag on = %+v", e)
	}
	if res, _ := r.post("/connect/proton/start", nil); res.StatusCode == http.StatusOK || res.StatusCode == http.StatusFound {
		t.Errorf("POST /connect/proton/start = %d, want a refusal", res.StatusCode)
	}
}
