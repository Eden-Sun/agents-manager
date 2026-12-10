package store

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/persona"
)

func TestFirstUpgradePreservesCustomBotPersonaAndEmbeddedBaseline(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	planted, err := SeedPersonaFrom(ctx, s, "custom newer text", "legacy_bot", "old binary text")
	if err != nil || !planted {
		t.Fatalf("legacy seed = %v, %v", planted, err)
	}
	row := mustGet(t, ctx, s)
	if row.PersonaText == nil || *row.PersonaText != "custom newer text" {
		t.Fatalf("persona text = %v", row.PersonaText)
	}
	if row.PersonaSource == nil || *row.PersonaSource != "legacy_bot" {
		t.Fatalf("persona source = %v", row.PersonaSource)
	}
	if row.PersonaSeedHash == nil || *row.PersonaSeedHash != persona.Hash("old binary text") {
		t.Fatalf("seed hash = %v", row.PersonaSeedHash)
	}
	if again, err := SeedPersonaIfEmpty(ctx, s, "another binary"); err != nil || again {
		t.Fatalf("seed over a custom persona must be refused: %v, %v", again, err)
	}
	if again, err := SeedPersonaFrom(ctx, s, "outdated bot projection", "legacy_bot", "old binary"); err != nil || again {
		t.Fatalf("legacy re-seed must be refused: %v, %v", again, err)
	}
	if got := mustGet(t, ctx, s).PersonaText; got == nil || *got != "custom newer text" {
		t.Fatalf("persona after refused seeds = %v", got)
	}
}
