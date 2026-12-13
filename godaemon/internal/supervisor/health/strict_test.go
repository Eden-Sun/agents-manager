package health

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestABlobBotNameMakesTheBotStoppedProbeBlindInsteadOfReadingIt(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	seedBot(t, s, "watched", "watched", 1)
	execSQL(t, s, "UPDATE bots SET name=CAST(name AS BLOB) WHERE id='watched'")
	p := Observe(ctx, s, observeSources(time.Now()), testThresholds())
	if !slices.Contains(p.Failed, KindBotStopped) {
		t.Fatalf("failed probes = %v, want %s: a BLOB name cannot be decoded, as sqlx's String", p.Failed, KindBotStopped)
	}
	for _, o := range p.Seen {
		if o.Kind == KindBotStopped {
			t.Fatalf("an undecodable bot row must not be reported: %+v", o)
		}
	}
	execSQL(t, s, "UPDATE bots SET name=CAST(name AS TEXT) WHERE id='watched'")
	p = Observe(ctx, s, observeSources(time.Now()), testThresholds())
	if slices.Contains(p.Failed, KindBotStopped) {
		t.Fatalf("once the name is TEXT the probe runs: %v", p.Failed)
	}
}
