package runaux

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func TestWithAPIModelClonesTheRealRow(t *testing.T) {
	list := []Model{
		{"id": "muse-other-2", "display_name": "Other", "efforts": []any{"low"}},
		{"id": muse.APIModelRealID, "display_name": "Ember 1.1", "efforts": []any{"low", "high"}, "is_default": true},
	}
	out := withAPIModel(list)
	if len(out) != 3 {
		t.Fatalf("len = %d", len(out))
	}
	alias := out[2]
	if alias["id"] != muse.APIModelID || alias["display_name"] != muse.APIDisplayName || alias["is_default"] != false {
		t.Fatalf("alias row = %v", alias)
	}
	efforts, _ := alias["efforts"].([]any)
	if len(efforts) != 2 {
		t.Fatalf("alias efforts = %v", alias["efforts"])
	}
	if list[1]["id"] != muse.APIModelRealID {
		t.Fatal("real row must stay untouched")
	}
	none := withAPIModel([]Model{{"id": "muse-other-2"}})
	if len(none) != 1 {
		t.Fatalf("no real row means no alias, got %v", none)
	}
}

func TestClaudeMetaAPIModelsRows(t *testing.T) {
	rows := ClaudeMetaAPIModels()
	if len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	if rows[0]["id"] != muse.APIModelID || rows[0]["display_name"] != muse.APIDisplayName {
		t.Fatalf("ember row = %v", rows[0])
	}
	for _, row := range rows {
		if row["is_default"] != false {
			t.Fatalf("meta rows must not be default: %v", row)
		}
		efforts, _ := row["efforts"].([]any)
		if len(efforts) != 5 || efforts[0] != "low" || efforts[4] != "max" {
			t.Fatalf("efforts must be low..max: %v", row["efforts"])
		}
	}
}

func TestMuseAPIKeyReadyChecksExistenceOnly(t *testing.T) {
	if museAPIKeyReady("") {
		t.Fatal("empty key file is never ready")
	}
	if museAPIKeyReady(filepath.Join(t.TempDir(), "missing")) {
		t.Fatal("missing key file is not ready")
	}
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, []byte("test-key-value-that-must-not-leak"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !museAPIKeyReady(path) {
		t.Fatal("existing key file must be ready")
	}
}

func TestClaudeMetaModelsListedOnRemoteHost(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyPath, []byte("test-key-value-that-must-not-leak"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &Models{ModelsDeps: ModelsDeps{
		Prefs: &fakePrefs{},
		Hosts: &fakeHosts{names: []string{"local", "m4p"}},
		MuseAPI: func(context.Context) muse.APIConfig {
			return muse.APIConfig{Enabled: true, KeyFile: keyPath}
		},
	}}
	for _, host := range []string{"local", "m4p"} {
		got, err := m.fetch(context.Background(), host, kinds.MuseClaude, nil)
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		models, _ := got["models"].([]Model)
		if len(models) != 1 || models[0]["id"] != muse.APIModelID {
			t.Fatalf("%s models = %v, want the single Meta API model", host, models)
		}
	}
}
