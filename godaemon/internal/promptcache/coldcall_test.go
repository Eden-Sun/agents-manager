package promptcache

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

var coldBase = time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)

type coldLog struct {
	total int64
	lines []string
}

func (l *coldLog) model(name string) *coldLog {
	l.lines = append(l.lines, fmt.Sprintf(`{"timestamp":"2026-12-27T06:00:00.000Z","type":"turn_context","payload":{"model":%q}}`, name))
	return l
}

func (l *coldLog) event(after time.Duration, input, cached int64, pct float64, minutes int, reset time.Time) *coldLog {
	l.lines = append(l.lines, fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d},"last_token_usage":{"input_tokens":%d,"cached_input_tokens":%d},"model_context_window":400000},"rate_limits":{"limit_id":"codex","plan_type":"plus","primary":{"used_percent":%v,"window_minutes":%d,"resets_at":%d}}}}`,
		coldBase.Add(after).Format("2006-01-02T15:04:05.000Z"), l.total, input, cached, pct, minutes, reset.Unix()))
	return l
}

func (l *coldLog) call(after time.Duration, input, cached int64, pct float64) *coldLog {
	l.total += input
	return l.event(after, input, cached, pct, 300, coldBase.Add(4*time.Hour))
}

func (l *coldLog) text() string { return strings.Join(l.lines, "\n") + "\n" }

func coldPcts(calls []ColdCall) []float64 {
	var out []float64
	for _, c := range calls {
		out = append(out, c.Pct)
	}
	return out
}

func TestTheCostOfAColdCallIsReadFromTheNextTokenCount(t *testing.T) {
	log := (&coldLog{}).model("gpt-6.3-astra").call(0, 100_000, 99_000, 3).call(time.Minute, 150_000, 10_000, 40).call(2*time.Minute, 151_000, 150_000, 46).call(3*time.Minute, 152_000, 151_000, 90)
	var tracker callTracker
	got := tracker.feed(log.text())
	if len(got) != 1 || got[0] != (ColdCall{At: coldBase.Add(time.Minute), Model: "gpt-6.3-astra", Plan: "plus", Uncached: 140_000, Cached: 10_000, Pct: 6, ResetsAt: coldBase.Add(4 * time.Hour)}) {
		t.Fatalf("%+v", got)
	}
}

func TestAColdCallSplitOverTwoReadsIsCountedOnce(t *testing.T) {
	log := (&coldLog{}).model("m").call(0, 150_000, 0, 10).call(time.Minute, 151_000, 150_000, 17)
	var tracker callTracker
	first := tracker.feed(strings.Join(log.lines[:2], "\n") + "\n")
	second := tracker.feed(log.lines[2] + "\n")
	if len(first) != 0 || !slices.Equal(coldPcts(second), []float64{7}) || len(tracker.feed("")) != 0 {
		t.Fatal(first, second)
	}
}

func TestPairsThatDoNotShowTheCostOfOneCallAreNoSamples(t *testing.T) {
	reset := coldBase.Add(4 * time.Hour)
	start := func() *coldLog { return (&coldLog{}).model("m").call(0, 150_000, 0, 10) }
	next := func(l *coldLog, after time.Duration, pct float64, minutes int, reset time.Time) *coldLog {
		l.total += 151_000
		return l.event(after, 151_000, 150_000, pct, minutes, reset)
	}
	skipped := start()
	skipped.total += 9_000
	unknown := &coldLog{}
	cases := map[string]struct {
		log  *coldLog
		want []float64
	}{
		"good":                       {start().call(time.Minute, 151_000, 150_000, 17), []float64{7}},
		"window moved within 2 min":  {next(start(), time.Minute, 17, 300, reset.Add(90*time.Second)), []float64{7}},
		"another window":             {next(start(), time.Minute, 17, 300, reset.Add(3*time.Minute)), nil},
		"percent fell":               {start().call(time.Minute, 151_000, 150_000, 2), nil},
		"percent did not move":       {start().call(time.Minute, 151_000, 150_000, 10), nil},
		"window full":                {start().call(time.Minute, 151_000, 150_000, 100), nil},
		"next call too late":         {start().call(6*time.Minute, 151_000, 150_000, 17), nil},
		"no 5h window":               {next(start(), time.Minute, 17, 10080, reset), nil},
		"a call missing in between":  {skipped.call(time.Minute, 151_000, 150_000, 17), nil},
		"model not known":            {unknown.call(0, 150_000, 0, 10).call(time.Minute, 151_000, 150_000, 17), nil},
		"compaction in between":      {start().event(time.Second, 0, 0, 12, 300, reset).call(time.Minute, 60_000, 0, 17), nil},
		"repeated event is one call": {start().event(time.Second, 150_000, 0, 12, 300, reset).call(time.Minute, 151_000, 150_000, 17), []float64{7}},
		"49,999 uncached":            {(&coldLog{}).model("m").call(0, 150_000, 100_001, 10).call(time.Minute, 151_000, 150_000, 17), nil},
	}
	for name, c := range cases {
		var tracker callTracker
		if got := coldPcts(tracker.feed(c.log.text())); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestASampleBelongsToTheModelThatMadeTheCall(t *testing.T) {
	log := (&coldLog{}).model("old").call(0, 150_000, 0, 10).model("new").call(time.Minute, 151_000, 0, 17).call(2*time.Minute, 152_000, 151_000, 20)
	var tracker callTracker
	got := tracker.feed(log.text())
	if len(got) != 2 || got[0].Model != "old" || got[0].Pct != 7 || got[1].Model != "new" || got[1].Pct != 3 {
		t.Fatalf("%+v", got)
	}
}

func TestTheCostIsShownOnlyWithARateAndAContext(t *testing.T) {
	s, clock := newStore()
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	write := func(text string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		s.RefreshLocal(t.Context(), localfs.New(), "r", "s", func(context.Context) (string, bool) { return path, true })
	}
	shown := func() any {
		run := map[string]any{"id": "r"}
		s.Annotate(run, "codex", clock.Now(), nil)
		return run["prompt_cache"].(map[string]any)["cold_five_hour_pct"]
	}
	log := (&coldLog{}).model("m").call(0, 150_000, 0, 10).call(time.Minute, 164_000, 150_000, 17)
	write(log.text())
	if shown() != nil || s.CodexModel("r") != "m" || len(s.TakeColdCalls("r")) != 1 || len(s.TakeColdCalls("r")) != 0 {
		t.Fatal(shown(), s.CodexModel("r"))
	}
	if !s.SetColdRate("r", &ColdRate{PctPerToken: 0.00005, Cached: 10_000}) || shown() != 7.7 {
		t.Fatal(shown())
	}
	if s.SetColdRate("r", &ColdRate{PctPerToken: 0.00005, Cached: 10_000}) {
		t.Fatal("an unchanged number was reported as a change")
	}
	write((&coldLog{total: log.total}).event(2*time.Minute, 0, 0, 20, 300, coldBase).text())
	if shown() != nil {
		t.Fatal("a compacted context has no known size", shown())
	}
	if s.SetColdRate("missing", &ColdRate{}) {
		t.Fatal("an unknown run changed")
	}
}
