package quota

import (
	"math"
	"testing"
	"time"
)

func (e *ratioEnv) coldSample(age time.Duration, model string, uncached int64, pct float64) ColdSample {
	at := e.now.Add(-age)
	return ColdSample{At: at, Model: model, Plan: "pro", Uncached: uncached, Pct: pct, ResetsAt: at.Add(time.Hour)}
}

func wantRate(t *testing.T, s *Store, key, model string, tokensPerPct float64) {
	t.Helper()
	r, ok := s.ColdRate(key, model)
	if tokensPerPct == 0 {
		if ok {
			t.Fatalf("%s %s: %+v, want none", key, model, r)
		}
		return
	}
	if !ok || math.Abs(1/r.PctPerToken-tokensPerPct) > 0.01 {
		t.Fatalf("%s %s: %+v %v, want 1/%v", key, model, r, ok, tokensPerPct)
	}
}

func TestTheColdRateIsTheMedianPerAccountAndModel(t *testing.T) {
	e := newRatioEnv(t)
	e.s.Set(LocalHost, "codex", e.read("codex", "codex-app-server", 10, 20))
	e.s.Set(LocalHost, "codex:co1", e.read("codex", "codex-app-server", 10, 20))
	add := func(key, model string, n int, uncached int64, pct float64) {
		for i := range n {
			e.s.AddColdSample(key, e.coldSample(time.Duration(i+1)*time.Hour, model, uncached, pct))
		}
	}
	add("codex", "a", 2, 100_000, 5)
	wantRate(t, e.s, "codex", "a", 0)
	e.s.AddColdSample("codex", e.coldSample(30*time.Minute, "a", 100_000, 50))
	wantRate(t, e.s, "codex", "a", 20_000)
	add("codex", "b", 3, 100_000, 2)
	add("codex:co1", "a", 3, 100_000, 10)
	wantRate(t, e.s, "codex", "a", 20_000)
	wantRate(t, e.s, "codex", "b", 50_000)
	wantRate(t, e.s, "codex:co1", "a", 10_000)
	wantRate(t, e.s, "codex:co1", "b", 50_000)
	wantRate(t, e.s, "codex", "", 0)
}

func TestColdSamplesSurviveARestartAndAreNotCountedTwice(t *testing.T) {
	e := newRatioEnv(t)
	e.s.Set(LocalHost, "codex", e.read("codex", "codex-app-server", 10, 20))
	before := e.rows(t)
	sample := func(i int) ColdSample {
		x := e.coldSample(time.Duration(i)*time.Hour, "a", 100_000, float64(5*i))
		x.Cached = 9_000
		return x
	}
	for i := 1; i <= 3; i++ {
		e.s.AddColdSample("codex", sample(i))
	}
	if r, ok := e.s.ColdRate("codex", "a"); !ok || r.Cached != 9_000 {
		t.Fatal(r, ok)
	}
	s := e.restart()
	if _, err := s.LoadCache(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, ok := s.ColdRate("codex", "a"); !ok || r.Cached != 0 || r.PctPerToken != 10.0/100_000 {
		t.Fatal(r, ok)
	}
	s.AddColdSample("codex", sample(3))
	if r, _ := s.ColdRate("codex", "a"); r.Cached != 9_000 || r.PctPerToken != 10.0/100_000 || e.rows(t) != before+3 {
		t.Fatal(r, e.rows(t))
	}
	if err := s.RefreshRatios(t.Context()); err != nil {
		t.Fatal(err)
	}
	for id := range s.ratios {
		if id.pool != poolMain {
			t.Fatal("a cold sample reached the week ratio", id)
		}
	}
}

func TestOldSamplesAnotherPlanAndNoFiveHourWindowGiveNoRate(t *testing.T) {
	e := newRatioEnv(t)
	q := e.read("codex", "codex-app-server", 10, 20)
	e.s.Set(LocalHost, "codex", q)
	for i := range 3 {
		e.s.AddColdSample("codex", e.coldSample(time.Duration(i+1)*time.Hour, "a", 100_000, 5))
		e.s.AddColdSample("codex", e.coldSample(ColdKeep+time.Duration(i+1)*time.Hour, "old", 100_000, 5))
	}
	wantRate(t, e.s, "codex", "a", 20_000)
	wantRate(t, e.s, "codex", "old", 0)
	q.Plan = strp("plus")
	e.s.quotas["codex"] = q
	wantRate(t, e.s, "codex", "a", 0)
	q.Plan, q.FiveHour = strp("pro"), nil
	e.s.quotas["codex"] = q
	wantRate(t, e.s, "codex", "a", 0)
	q.FiveHour = &Window{UsedPct: 1}
	e.s.quotas["codex"] = q
	e.now = e.now.Add(ColdKeep)
	wantRate(t, e.s, "codex", "a", 0)
}

func TestOnlyTheLatestTwentySamplesCount(t *testing.T) {
	e := newRatioEnv(t)
	e.s.Set(LocalHost, "codex", e.read("codex", "codex-app-server", 10, 20))
	for i := range 60 {
		pct := 10.0
		if i < coldLatest {
			pct = 5
		}
		e.s.AddColdSample("codex", e.coldSample(time.Duration(i+1)*time.Hour, "a", 100_000, pct))
	}
	wantRate(t, e.s, "codex", "a", 20_000)
}

func TestACodexKeyShortOfSamplesBorrowsFromOtherHostsOfTheSameKind(t *testing.T) {
	e := newRatioEnv(t)
	for _, k := range []string{"codex", "codex:co1"} {
		e.s.Set(LocalHost, k, e.read("codex", "codex-app-server", 10, 20))
	}
	e.s.Set("m4p", "codex", e.read("codex", "codex-app-server", 10, 20))
	add := func(key string, n int, pct float64) {
		for i := range n {
			e.s.AddColdSample(key, e.coldSample(time.Duration(i+1)*time.Hour, "a", 100_000, pct))
		}
	}
	add("m4p/codex", 1, 5)
	wantRate(t, e.s, "m4p/codex", "a", 0)
	add("grok", 3, 1)
	wantRate(t, e.s, "m4p/codex", "a", 0)
	add("codex", 3, 10)
	wantRate(t, e.s, "m4p/codex", "a", 10_000)
	wantRate(t, e.s, "codex:co1", "a", 10_000)
	wantRate(t, e.s, "m4p/codex", "b", 0)
	add("m4p/codex", 3, 5)
	wantRate(t, e.s, "m4p/codex", "a", 20_000)
}
