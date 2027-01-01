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

type coldStub map[string][]qm.ColdSample

func (c coldStub) AddColdSample(key string, s qm.ColdSample) { c[key] = append(c[key], s) }

func (c coldStub) ColdRate(key, model string) (qm.ColdRate, bool) {
	n := len(c[key])
	return qm.ColdRate{PctPerToken: float64(n), Cached: 5}, n > 0 && model == "m"
}

func TestColdCallsAreLearnedForTheAccountOfTheRun(t *testing.T) {
	f := newCodexFixture(t)
	cold := coldStub{}
	f.d.Cold = cold
	started := qm.FormatTime(f.now)
	f.runs = []CodexPaneRun{{RunID: "a", PaneID: "pa", Started: &started}, {RunID: "b", PaneID: "pb", Identity: strp("co1"), Started: &started}}
	fence := ports.HostFence{HostID: ports.HostID(qm.LocalHost), Generation: 1}
	calls := []promptcache.ColdCall{{At: f.now.Add(-time.Hour), Model: "m"}, {At: f.now.Add(time.Minute), Model: "m"}}
	rate, ok := f.d.LearnCold(t.Context(), fence, "b", "m", calls)
	if !ok || rate == nil || *rate != (promptcache.ColdRate{PctPerToken: 1, Cached: 5}) || len(cold) != 1 || len(cold["codex:co1"]) != 1 {
		t.Fatal(ok, rate, cold)
	}
	for _, c := range []struct{ run, model string }{{"a", "m"}, {"b", "other"}} {
		if rate, ok := f.d.LearnCold(t.Context(), fence, c.run, c.model, nil); !ok || rate != nil {
			t.Fatal(c, ok, rate)
		}
	}
	if _, ok := f.d.LearnCold(t.Context(), fence, "gone", "m", calls); ok || len(cold) != 1 {
		t.Fatal("a run that is not there was learned from", cold)
	}
}

func TestCodexRunReadingsWaitUntilTheHostsIdentitiesAreKnown(t *testing.T) {
	f := newCodexFixture(t)
	started := qm.FormatTime(f.now)
	f.runs = []CodexPaneRun{{RunID: "a", PaneID: "pa", Identity: strp("co1"), Started: &started, ScreenAt: &started}}
	f.screens["pa"] = codexScreen(80)
	known := false
	f.d.Undecided = func(_ string, identity *string) bool { return identity != nil && !known }
	fence := ports.HostFence{HostID: ports.HostID(qm.LocalHost), Generation: 1}
	line := promptcache.RateLimits{At: f.now.Add(time.Minute), Windows: []promptcache.RateWindow{{UsedPct: 90, Minutes: 300}}}
	f.d.StoreRollout(t.Context(), fence, "a", line)
	if n := f.d.RefreshFromPanes(t.Context(), qm.LocalHost); n != 0 || len(f.store.set) != 0 {
		t.Fatal("a reading was filed under a guessed account", n, f.store.set)
	}
	if len(f.footers) != 1 {
		t.Fatal("the footer does not depend on the account", f.footers)
	}
	known = true
	if n := f.d.RefreshFromPanes(t.Context(), qm.LocalHost); n != 1 || f.store.set["codex:co1"].FiveHour == nil {
		t.Fatal(n, f.store.set)
	}
	f.d.StoreRollout(t.Context(), fence, "a", line)
	if f.store.set["codex:co1"].FiveHour.UsedPct != 90 {
		t.Fatal(f.store.set)
	}
}

func TestACodexPaneReadWhileDetectionFinishesIsFiledUnderTheKnownAccount(t *testing.T) {
	f := newCodexFixture(t)
	at := qm.FormatTime(f.now)
	f.runs = []CodexPaneRun{{RunID: "a", PaneID: "pa", Identity: strp("co0"), ScreenAt: &at}}
	known := false
	f.d.Undecided = func(string, *string) bool { return !known }
	f.d.Base = func(_, kind string, identity *string) string {
		if known {
			return kind
		}
		return kind + ":" + *identity
	}
	f.d.ReadPane = func(context.Context, ports.HostFence, string) (string, error) {
		known = true
		return codexScreen(80), nil
	}
	f.d.RefreshFromPanes(t.Context(), qm.LocalHost)
	if _, ok := f.store.set["codex"]; !ok || len(f.store.set) != 1 {
		t.Fatal(f.store.set)
	}
}
