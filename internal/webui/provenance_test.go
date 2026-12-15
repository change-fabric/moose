package webui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
		Provider string `json:"provider"`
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
	if len(p.Marks) != 3 || !have["google"] || !have["microsoft"] || !have["proton"] {
		t.Fatalf("want exactly the google, microsoft and proton marks, got %+v", have)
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

// TestProtonMarkRecordsOpenFollowUp keeps the Proton decision honest: the mark
// ships by the owner's decision, and the provenance says plainly that the media
// kit's attribution condition is not met in the tile and the written
// confirmation from the vendor has not been obtained.
func TestProtonMarkRecordsOpenFollowUp(t *testing.T) {
	p := readProvenance(t)
	if len(p.NotShipped) != 0 {
		t.Errorf("not_shipped should be empty once Proton ships, got %+v", p.NotShipped)
	}
	for _, m := range p.Marks {
		if m.Provider != "proton" {
			continue
		}
		for _, want := range []string{
			"These images and brand assets may be freely used, provided the accompanying media refers back to proton.me.",
			"without our prior written permission in each instance",
			"attribution condition is NOT met",
			"has NOT been obtained",
		} {
			if !strings.Contains(m.Terms, want) {
				t.Errorf("proton terms lack %q", want)
			}
		}
		return
	}
	t.Error("no proton mark in PROVENANCE.json")
}
