package codexhook

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type trustEditFixture struct {
	Name    string `json:"name"`
	Input   string `json:"input"`
	Key     string `json:"key"`
	Hash    string `json:"hash"`
	Changed bool   `json:"changed"`
	Output  string `json:"output"`
	Error   string `json:"error"`
}

type trustRemoveFixture struct {
	Name    string `json:"name"`
	Input   string `json:"input"`
	Key     string `json:"key"`
	Changed bool   `json:"changed"`
	Output  string `json:"output"`
	Error   string `json:"error"`
}

type obsTrustFixture struct {
	Name      string `json:"name"`
	Input     string `json:"input"`
	HooksPath string `json:"hooks_path"`
	Command   string `json:"command"`
	Positions []int  `json:"positions"`
	Force     bool   `json:"force"`
	Changed   bool   `json:"changed"`
	Output    string `json:"output"`
	Error     string `json:"error"`
}

type obsRemoveSlotFixture struct {
	Event string `json:"event"`
	Index int    `json:"index"`
}

type obsRemoveFixture struct {
	Name      string                 `json:"name"`
	Input     string                 `json:"input"`
	HooksPath string                 `json:"hooks_path"`
	Positions []obsRemoveSlotFixture `json:"positions"`
	Changed   bool                   `json:"changed"`
	Output    string                 `json:"output"`
	Error     string                 `json:"error"`
}

type trustHashFixture struct {
	Name    string `json:"name"`
	Event   string `json:"event"`
	Command string `json:"command"`
	Hash    string `json:"hash"`
}

type trustFixtureBundle struct {
	TrustEdit              []trustEditFixture   `json:"trust_edit"`
	TrustRemoveEdit        []trustRemoveFixture `json:"trust_remove_edit"`
	ObservationTrust       []obsTrustFixture    `json:"observation_trust"`
	ObservationRemoveTrust []obsRemoveFixture   `json:"observation_remove_trust"`
	TrustHash              []trustHashFixture   `json:"trust_hash"`
}

func loadTrustFixtures(t *testing.T) trustFixtureBundle {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "trust_fixtures.json"))
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var bundle trustFixtureBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		t.Fatalf("unmarshal fixtures: %v", err)
	}
	return bundle
}

func TestTrustEditMatchesRustFixturesByteForByte(t *testing.T) {
	bundle := loadTrustFixtures(t)
	if len(bundle.TrustEdit) == 0 {
		t.Fatal("no trust_edit fixtures loaded")
	}
	for _, tc := range bundle.TrustEdit {
		t.Run(tc.Name, func(t *testing.T) {
			got, changed, err := TrustEdit(tc.Input, tc.Key, tc.Hash)
			if tc.Error != "" {
				if err == nil {
					t.Fatalf("expected error %q, got nil (changed=%v output=%q)", tc.Error, changed, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if changed != tc.Changed {
				t.Fatalf("changed=%v want %v (got=%q want=%q)", changed, tc.Changed, got, tc.Output)
			}
			if got != tc.Output {
				t.Fatalf("byte mismatch\n got: %q\nwant: %q", got, tc.Output)
			}
		})
	}
}

func TestTrustRemoveEditMatchesRustFixturesByteForByte(t *testing.T) {
	bundle := loadTrustFixtures(t)
	if len(bundle.TrustRemoveEdit) == 0 {
		t.Fatal("no trust_remove_edit fixtures loaded")
	}
	for _, tc := range bundle.TrustRemoveEdit {
		t.Run(tc.Name, func(t *testing.T) {
			got, changed, err := TrustRemoveEdit(tc.Input, tc.Key)
			if tc.Error != "" {
				if err == nil {
					t.Fatalf("expected error %q, got nil (changed=%v output=%q)", tc.Error, changed, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if changed != tc.Changed {
				t.Fatalf("changed=%v want %v (got=%q want=%q)", changed, tc.Changed, got, tc.Output)
			}
			if got != tc.Output {
				t.Fatalf("byte mismatch\n got: %q\nwant: %q", got, tc.Output)
			}
		})
	}
}

func TestObservationTrustMatchesRustFixturesByteForByte(t *testing.T) {
	bundle := loadTrustFixtures(t)
	if len(bundle.ObservationTrust) == 0 {
		t.Fatal("no observation_trust fixtures loaded")
	}
	for _, tc := range bundle.ObservationTrust {
		t.Run(tc.Name, func(t *testing.T) {
			got, changed, err := ObservationTrust(tc.Input, tc.HooksPath, tc.Command, tc.Positions, tc.Force)
			if tc.Error != "" {
				if err == nil {
					t.Fatalf("expected error %q, got nil (changed=%v output=%q)", tc.Error, changed, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if changed != tc.Changed {
				t.Fatalf("changed=%v want %v (got=%q want=%q)", changed, tc.Changed, got, tc.Output)
			}
			if got != tc.Output {
				t.Fatalf("byte mismatch\n got: %q\nwant: %q", got, tc.Output)
			}
		})
	}
}

func TestObservationRemoveTrustMatchesRustFixturesByteForByte(t *testing.T) {
	bundle := loadTrustFixtures(t)
	if len(bundle.ObservationRemoveTrust) == 0 {
		t.Fatal("no observation_remove_trust fixtures loaded")
	}
	for _, tc := range bundle.ObservationRemoveTrust {
		t.Run(tc.Name, func(t *testing.T) {
			slots := make([]ObservedSlot, len(tc.Positions))
			for i, p := range tc.Positions {
				slots[i] = ObservedSlot(p)
			}
			got, changed, err := ObservationRemoveTrust(tc.Input, tc.HooksPath, slots)
			if tc.Error != "" {
				if err == nil {
					t.Fatalf("expected error %q, got nil (changed=%v output=%q)", tc.Error, changed, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if changed != tc.Changed {
				t.Fatalf("changed=%v want %v (got=%q want=%q)", changed, tc.Changed, got, tc.Output)
			}
			if got != tc.Output {
				t.Fatalf("byte mismatch\n got: %q\nwant: %q", got, tc.Output)
			}
		})
	}
}

func TestTrustHashMatchesRustFixturesIncludingU2028AndU2029(t *testing.T) {
	bundle := loadTrustFixtures(t)
	if len(bundle.TrustHash) == 0 {
		t.Fatal("no trust_hash fixtures loaded")
	}
	for _, tc := range bundle.TrustHash {
		t.Run(tc.Name, func(t *testing.T) {
			got := TrustHash(tc.Event, tc.Command)
			if got != tc.Hash {
				t.Fatalf("got %s want %s", got, tc.Hash)
			}
		})
	}

	raw := "{\"event_name\":\"stop\",\"hooks\":[{\"async\":false,\"command\":\"a\u2028b\u2029c\",\"timeout\":5,\"type\":\"command\"}]}"
	sum := sha256.Sum256([]byte(raw))
	want := "sha256:" + hex.EncodeToString(sum[:])
	if got := TrustHash("stop", "a\u2028b\u2029c"); got != want {
		t.Fatalf("U+2028/U+2029 must not be escaped: got %s want %s", got, want)
	}
}

func TestValidateTOML10OutputRejectsRedefinitions(t *testing.T) {
	bad := map[string]string{
		"redefine_dotted_root":  "hooks.state.k.other = 1\n\n[hooks.state.k]\ntrusted_hash = \"sha256:a\"\n",
		"redefine_dotted_hooks": "[hooks]\nstate.k.other = 1\n\n[hooks.state.k]\ntrusted_hash = \"sha256:a\"\n",
		"redefine_dotted_state": "[hooks.state]\nk.other = 1\n\n[hooks.state.k]\ntrusted_hash = \"sha256:a\"\n",
		"duplicate_table":       "[hooks.state.k]\ntrusted_hash = \"sha256:a\"\n\n[hooks.state.k]\nother = 1\n",
	}
	for name, doc := range bad {
		if err := validateTOML10Output(doc); err == nil {
			t.Fatalf("%s: expected TOML 1.0 validator error", name)
		}
	}
	good := map[string]string{
		"ancestor_dotted_subtable":  "hooks.other = 1\n\n[hooks.state.k]\ntrusted_hash = \"sha256:a\"\n",
		"array_of_tables":           "[[mcp_servers]]\nname = \"a\"\n\n[[mcp_servers]]\nname = \"b\"\n",
		"array_of_tables_subtables": "[[a]]\n[a.b]\nx = 1\n[[a]]\n[a.b]\nx = 2\n",
	}
	for name, doc := range good {
		if err := validateTOML10Output(doc); err != nil {
			t.Fatalf("%s: unexpected error: %v", name, err)
		}
	}
}
