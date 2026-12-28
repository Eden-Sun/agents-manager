package keepwarm

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	"math"
	"testing"
	"time"
)

func TestThresholds(t *testing.T) {
	if KeepWarmAfterSecs != 3480 || HotCompactMinTokens != 200_000 || ClaudeWarmCompactMinTokens != 324_000 {
		t.Fatal("thresholds")
	}
	cw := func(size string) *string { return ptr(`{"context_window":{"context_window_size":` + size + `}}`) }
	v358 := func(used, pct, size string) *string {
		return ptr(`{"version":"2.1.358","context_window":{"context_window_size":` + size + `,"total_input_tokens":` + used + `,"used_percentage":` + pct + `}}`)
	}
	v335 := func(used, pct, size string) *string {
		return ptr(`{"version":"2.1.335","context_window":{"context_window_size":` + size + `,"total_input_tokens":` + used + `,"used_percentage":` + pct + `}}`)
	}
	u32 := func(v uint32) *uint32 { return &v }
	for i, c := range []struct {
		kind   string
		status *string
		ctx    *uint32
		want   float64
	}{
		{"claude", v358("324000", "81", "1000000"), nil, 324_000},
		{"claude", v358("280000", "70", "1000000"), nil, 324_000},
		{"claude", v358("250000", "50", "1000000"), nil, 412_283},
		{"claude", v335("280000", "28", "1000000"), nil, 324_000},
		{"claude", cw("1000000"), nil, 324_000},
		{"claude", cw("1000000"), u32(400_000), 324_000},
		{"muse-claude", cw("1000000"), u32(400_000), 324_000},
		{"claude", cw("1000000"), u32(500_000), 412_283},
		{"claude", cw("1000000"), u32(200_000), 147_433},
		{"claude", cw("1000000"), u32(1_000_000), 853_700},
		{"claude", v358("250000", "50", "1000000"), u32(400_000), 324_000},
		{"claude", nil, u32(400_000), 324_000},
		{"claude", nil, nil, 324_000},
		{"claude", ptr(`{"version":"2.1.358","context_window":{"context_window_size":1000000,"total_input_tokens":250000,"used_percentage":50},"_agm_resumed_context":true}`), nil, 324_000},
		{"codex", cw("1000000"), u32(400_000), 200_000},
		{"agy", cw("1000000"), u32(400_000), 200_000},
		{"grok", cw("1000000"), u32(400_000), 200_000},
	} {
		if got := WarmCompactMinTokens(c.kind, c.status, c.ctx); got != c.want {
			t.Errorf("case %d (%s): got %v want %v", i, c.kind, got, c.want)
		}
	}
}

func TestTheWarmCompactionsOwnActivityIsNotANewAnchor(t *testing.T) {
	at := func(m int) time.Time { return epoch.Add(time.Duration(m) * time.Minute) }
	for m, want := range map[int]bool{0: true, 3: true, 30: false, -120: false} {
		if IsWarmCompactEcho(at(m), &epoch) != want {
			t.Fatalf("echo at %d", m)
		}
	}
	if IsWarmCompactEcho(epoch, nil) {
		t.Fatal("no compact")
	}
}

func inputs(age, cacheAge int64, kept int64, over bool) PlanInputs {
	i := PlanInputs{AgeSecs: age * 60, CacheAgeSecs: cacheAge * 60, TTLSecs: 3600, ContextOver: over, KeepWarmAfterSecs: KeepWarmAfterSecs}
	if kept >= 0 {
		i.KeptAgeSecs = ptr(kept * 60)
	}
	return i
}

func TestDecideStep(t *testing.T) {
	done := inputs(116, 58, 58, true)
	done.CompactedSinceAnchor = true
	anchored := CompactRule{AnchoredAfterSecs: ptr(int64(110 * 60))}
	for i, c := range []struct {
		in   PlanInputs
		rule CompactRule
		want Step
	}{
		{inputs(57, 57, -1, true), CompactRule{}, StepWait},
		{inputs(58, 58, -1, true), CompactRule{}, StepKeepWarm},
		{inputs(116, 58, -1, true), CompactRule{}, StepWait},
		{inputs(116, 58, 58, true), CompactRule{}, StepWarmCompact},
		{inputs(115, 57, 57, true), CompactRule{}, StepWarmCompact},
		{inputs(114, 56, 56, true), CompactRule{}, StepWarmCompact},
		{inputs(113, 55, 55, true), CompactRule{}, StepWait},
		{inputs(116, 58, 58, false), CompactRule{}, StepWait},
		{inputs(130, 60, 60, true), CompactRule{}, StepWait},
		{inputs(117, 59, 59, true), CompactRule{}, StepWait},
		{done, CompactRule{}, StepWait},
		{inputs(110, 52, 52, true), anchored, StepWarmCompact},
		{inputs(110, 58, 58, true), anchored, StepWarmCompact},
		{inputs(110, 59, 59, true), anchored, StepWait},
		{inputs(110, 52, 52, false), anchored, StepWait},
		{inputs(111, 111, -1, true), anchored, StepWait},
		{inputs(58, 58, -1, true), anchored, StepKeepWarm},
	} {
		if got := DecideStep(c.in, c.rule); got != c.want {
			t.Errorf("case %d: got %d want %d", i, got, c.want)
		}
	}
}

func TestDecideFrozen(t *testing.T) {
	if DecideFrozen(54*60, 3600, false, true) != StepWarmCompact || DecideFrozen(58*60-1, 3600, false, true) != StepWarmCompact {
		t.Fatal("due")
	}
	for i, got := range []Step{
		DecideFrozen(55*60, 3600, true, true),
		DecideFrozen(55*60, 3600, false, false),
		DecideFrozen(4*60, 5*60, false, true),
		DecideFrozen(54*60-1, 3600, false, true),
		DecideFrozen(58*60, 3600, false, true),
	} {
		if got != StepWait {
			t.Errorf("case %d", i)
		}
	}
}

func TestOnlyAnIdlePrimaryClaudeAgyOrCodexWithNothingPendingIsTouched(t *testing.T) {
	if !Eligible("claude", true, "running", "idle", false, false) || !Eligible("agy", true, "running", "idle", false, false) || !Eligible("codex", true, "running", "idle", false, false) {
		t.Fatal("eligible")
	}
	for i, got := range []bool{
		Eligible("codex", false, "running", "idle", false, false),
		Eligible("grok", true, "running", "idle", false, false),
		Eligible("agy", false, "running", "idle", false, false),
		Eligible("claude", false, "running", "idle", false, false),
		Eligible("claude", true, "stopping", "idle", false, false),
		Eligible("claude", true, "running", "blocked", false, false),
		Eligible("claude", true, "running", "working", false, false),
		Eligible("claude", true, "running", "unknown", false, false),
		Eligible("claude", true, "running", "idle", true, false),
		Eligible("claude", true, "running", "idle", false, true),
	} {
		if got {
			t.Errorf("case %d", i)
		}
	}
}

func TestClaudeContextTokens(t *testing.T) {
	cw := func(body string) *string { return ptr(`{"context_window":` + body + `}`) }
	for i, c := range []struct {
		kind   string
		status *string
		want   float64
	}{
		{"claude", cw(`{"context_window_size":1000000,"total_input_tokens":285000}`), 285000},
		{"claude", cw(`{"context_window_size":1000000,"total_input_tokens":9999999,"current_usage":{"input_tokens":1000,"cache_read_input_tokens":240000}}`), 241000},
		{"claude", cw(`{"context_window_size":1000000,"used_percentage":40}`), -1},
		{"claude", cw(`{"context_window_size":1000000,"total_input_tokens":null,"current_usage":{"input_tokens":5000}}`), -1},
		{"codex", cw(`{"context_window_size":1000,"total_input_tokens":500}`), -1},
		{"claude", ptr(`{"context_window":{"context_window_size":1000000,"total_input_tokens":200000},"_agm_resumed_context":true}`), -1},
		{"agy", cw(`{"context_window_size":1000000,"total_input_tokens":250000}`), 250000},
	} {
		got, ok := ContextUsedTokensHot(c.kind, c.status)
		if !ok {
			got = -1
		}
		if got != c.want {
			t.Errorf("case %d: %v want %v", i, got, c.want)
		}
	}
}

func TestContextUsedPct(t *testing.T) {
	cw := func(body string) *string { return ptr(`{"context_window":` + body + `}`) }
	v336 := func(body string) *string { return ptr(`{"version":"2.1.336","context_window":` + body + `}`) }
	used := func(p string) *string { return cw(`{"used_percentage":` + p + `,"context_window_size":1000000}`) }
	for i, c := range []struct {
		kind   string
		status *string
		want   float64
	}{
		{"claude", used("45"), 45},
		{"claude", used("12.5"), 12.5},
		{"claude", used("null"), -1},
		{"claude", ptr("{}"), -1},
		{"claude", ptr("壞掉"), -1},
		{"claude", nil, -1},
		{"grok", used("90"), -1},
		{"codex", used("90"), -1},
		{"agy", cw(`{"used_percentage":12}`), 12},
		{"claude", ptr(`{"_agm_resumed_context":"s1","context_window":{"used_percentage":95,"context_window_size":1000000}}`), -1},
		{"claude", ptr(`{"_agm_context_invalidated":"s1","context_window":{"used_percentage":95,"context_window_size":1000000}}`), -1},
		{"claude", cw(`{"used_percentage":57,"context_window_size":1000000,"total_input_tokens":284905}`), 28.4905},
		{"claude", cw(`{"used_percentage":37,"context_window_size":1000000,"total_input_tokens":374765}`), 37.4765},
		{"claude", cw(`{"used_percentage":57,"total_input_tokens":284905}`), 57},
		{"claude", cw(`{"used_percentage":57,"context_window_size":0,"total_input_tokens":284905}`), 57},
		{"claude", v336(`{"used_percentage":57,"context_window_size":1000000}`), -1},
		{"claude", v336(`{"used_percentage":57,"context_window_size":1000000,"total_input_tokens":284905}`), 28.4905},
		{"claude", cw(`{"used_percentage":12,"context_window_size":1000000,"total_input_tokens":9999999,"current_usage":{"input_tokens":1000,"cache_creation_input_tokens":8000,"cache_read_input_tokens":441000}}`), 45},
		{"claude", cw(`{"used_percentage":12,"context_window_size":1000000,"total_input_tokens":9999999}`), 12},
		{"claude", cw(`{"used_percentage":12,"context_window_size":1000000,"total_input_tokens":9999999,"current_usage":{"input_tokens":2000000}}`), 12},
	} {
		got := -1.0
		if p := contextUsedPct(promptcache.New(portstest.NewFakeClock(0)), c.kind, "r1", c.status); p != nil {
			got = *p
		}
		if math.Abs(got-c.want) > 1e-6 {
			t.Errorf("case %d: %v want %v", i, got, c.want)
		}
	}
}
