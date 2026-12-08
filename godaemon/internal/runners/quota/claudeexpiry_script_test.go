package quota

import (
	"os"
	"path/filepath"
	"testing"
)

type batchCase struct {
	name    string
	force   bool
	dirs    map[string]string
	prev    map[string]AccountCredCache
	fixture string
}

func TestRemoteBatchScriptMatchesTheRustOracleBytes(t *testing.T) {
	cases := []batchCase{
		{
			name:    "mixed",
			dirs:    map[string]string{"cc0": "/home/u/.claude", "cc1": "/home/u/.claude-1"},
			prev:    map[string]AccountCredCache{"cc0": {Mtime: sp("100")}},
			fixture: "remote_batch_mixed.sh",
		},
		{
			name:    "force",
			force:   true,
			dirs:    map[string]string{"cc0": "/home/u/.claude", "cc1": "/home/u/.claude-1"},
			prev:    map[string]AccountCredCache{"cc0": {Mtime: sp("100")}},
			fixture: "remote_batch_force.sh",
		},
		{
			name:    "quoting",
			dirs:    map[string]string{"cc-2": "/x/it's here", "cc0": "/y:z@+"},
			prev:    map[string]AccountCredCache{"cc0": {Mtime: sp("5")}},
			fixture: "remote_batch_quoting.sh",
		},
		{
			name:    "empty",
			dirs:    map[string]string{},
			fixture: "remote_batch_empty.sh",
		},
	}
	for _, c := range cases {
		want, err := os.ReadFile(filepath.Join("testdata", c.fixture))
		if err != nil {
			t.Fatal(err)
		}
		got := BuildRemoteBatchScript(c.dirs, c.prev, c.force)
		if got != string(want) {
			t.Fatalf("%s: script bytes differ from the Rust oracle\n got: %q\nwant: %q", c.name, got, string(want))
		}
	}
}
