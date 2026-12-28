package quota

import (
	"testing"
	"time"
)

func TestClaudeSevenDayColdRateKeepsZeroSamples(t *testing.T) {
	old := clock
	defer func() { clock = old }()
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	clock = func() time.Time { return now }
	s := &Store{quotas: map[string]Quota{"claude": {SevenDay: &Window{}}}, cold: map[coldKey][]ColdSample{}}
	for i, pct := range []float64{0, 0, 1} {
		s.rememberCold("claude", ColdSample{At: now.Add(time.Duration(i) * time.Second), Model: "m", Uncached: 200000, Pct: pct, Window: sevenDayCold})
	}
	if s.rememberCold("codex", ColdSample{At: now, Model: "m", Uncached: 1, Pct: 0}) {
		t.Fatal("codex zero sample kept")
	}
	samples, ok := s.coldSamplesLocked("claude", "m", sevenDayCold)
	if !ok || len(samples) != 3 {
		t.Fatalf("%v %+v", ok, samples)
	}
}
