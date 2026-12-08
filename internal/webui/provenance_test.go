package webui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

const providerDir = "../../web/src/assets/providers"

type provenance struct {
	Marks []struct {
		File      string `json:"file"`
		Provider  string `json:"provider"`
		SourceURL string `json:"source_url"`
		Retrieved string `json:"retrieved"`
		SHA256    string `json:"sha256"`
		Terms     string `json:"terms"`
	} `json:"marks"`
	NotShipped []struct {
		Provider    string `json:"provider"`
		ArtworkGate string `json:"artwork_gate"`
		SourceURL   string `json:"source_url"`
		Terms       string `json:"terms"`
	} `json:"not_shipped"`
}

func readProvenance(t *testing.T) provenance {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(providerDir, "PROVENANCE.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p provenance
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestProviderArtworkMatchesProvenance pins every committed vendor mark to the
// bytes that were retrieved: each file is listed, carries a source, date and
// terms, and hashes to the recorded SHA-256; no unlisted file hides beside them.
func TestProviderArtworkMatchesProvenance(t *testing.T) {
	p := readProvenance(t)
	have := map[string]bool{}
	for _, m := range p.Marks {
		have[m.Provider] = true
	}
	if len(p.Marks) != 2 || !have["google"] || !have["microsoft"] {
		t.Fatalf("want exactly the google and microsoft marks, got %+v", have)
	}
	listed := map[string]bool{"PROVENANCE.json": true}
	for _, m := range p.Marks {
		listed[m.File] = true
		if m.SourceURL == "" || m.Retrieved == "" || m.Terms == "" || m.Provider == "" {
			t.Errorf("%s: provenance lacks source, date, provider or terms", m.File)
		}
		b, err := os.ReadFile(filepath.Join(providerDir, m.File))
		if err != nil {
			t.Errorf("%s: %v", m.File, err)
			continue
		}
		sum := sha256.Sum256(b)
		if got := hex.EncodeToString(sum[:]); got != m.SHA256 {
			t.Errorf("%s: sha256 %s, provenance says %s", m.File, got, m.SHA256)
		}
	}
	entries, err := os.ReadDir(providerDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !listed[e.Name()] {
			t.Errorf("%s is not listed in PROVENANCE.json", e.Name())
		}
	}
}

// TestProtonArtworkGateRecorded keeps the Proton decision honest: no Proton file
// ships, and the provenance says the gate did not pass.
func TestProtonArtworkGateRecorded(t *testing.T) {
	p := readProvenance(t)
	for _, m := range p.Marks {
		if m.Provider == "proton" {
			t.Fatal("a Proton mark is committed; the media kit terms for in-app use are unverified")
		}
	}
	for _, n := range p.NotShipped {
		if n.Provider == "proton" && n.ArtworkGate == "not_passed" && n.Terms != "" {
			return
		}
	}
	t.Error("PROVENANCE.json does not record the Proton artwork gate as not_passed")
}
