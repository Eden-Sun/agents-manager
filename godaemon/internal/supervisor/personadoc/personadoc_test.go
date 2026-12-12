package personadoc

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEmbeddedPersonasMatchDocsGoals(t *testing.T) {
	for name, got := range map[string]string{
		"agm-supervisor-persona.md": Patrol(),
		"agm-responder-persona.md":  Responder(),
	} {
		src, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "docs", "goals", name))
		if err != nil {
			t.Fatal(err)
		}
		if got != string(src) {
			t.Fatalf("embedded %s drifted from docs/goals/%s (len %d vs %d)", name, name, len(got), len(src))
		}
	}
}
