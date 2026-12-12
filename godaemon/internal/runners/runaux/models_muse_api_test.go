package runaux

import (
	"os"
	"path/filepath"
	"testing"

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
