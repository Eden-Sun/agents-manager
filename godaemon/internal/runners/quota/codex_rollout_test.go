package quota

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func TestCodexRolloutGoesToTheRunsAccountAndSkipsLinesFromBeforeTheRun(t *testing.T) {
	f := newCodexFixture(t)
	started := qm.FormatTime(f.now)
	f.runs = []CodexPaneRun{{RunID: "a", PaneID: "pa", Started: &started}, {RunID: "b", PaneID: "pb", Identity: strp("co1"), Started: &started}}
	fence := ports.HostFence{HostID: ports.HostID(qm.LocalHost), Generation: 1}
	reading := func(at time.Time, used float64) promptcache.RateLimits {
		return promptcache.RateLimits{At: at, Windows: []promptcache.RateWindow{{UsedPct: used, Minutes: 300}}}
	}
	f.d.StoreRollout(context.Background(), fence, "a", reading(f.now.Add(-time.Hour), 50))
	if len(f.store.set) != 0 {
		t.Fatal("a resumed session's old line counted", f.store.set)
	}
	f.d.StoreRollout(context.Background(), fence, "a", reading(f.now.Add(time.Minute), 20))
	f.d.StoreRollout(context.Background(), fence, "b", reading(f.now.Add(time.Minute), 90))
	if f.store.set["codex"].FiveHour.UsedPct != 20 || f.store.set["codex:co1"].FiveHour.UsedPct != 90 {
		t.Fatal(f.store.set)
	}
	var read []string
	f.d.ReadRollout = func(_ context.Context, run string) { read = append(read, run) }
	f.d.RefreshFromPanes(context.Background(), qm.LocalHost)
	if len(read) != 2 {
		t.Fatal(read)
	}
}
