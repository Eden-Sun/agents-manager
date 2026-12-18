package start

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestRequireCodexModelRefusesAnUnsetModel(t *testing.T) {
	set, blank := "gpt-5.5", "  "
	cases := []struct {
		name string
		bot  db.Bot
		ok   bool
	}{
		{"codex with a model", db.Bot{Kind: "codex", Model: &set}, true},
		{"codex with nil model", db.Bot{Kind: "codex"}, false},
		{"codex with blank model", db.Bot{Kind: "codex", Model: &blank}, false},
		{"claude without model", db.Bot{Kind: "claude"}, true},
		{"agy without model", db.Bot{Kind: "agy"}, true},
	}
	for _, c := range cases {
		err := requireCodexModel(c.bot)
		if (err == nil) != c.ok {
			t.Fatalf("%s: err = %v, want ok=%v", c.name, err, c.ok)
		}
	}
}
