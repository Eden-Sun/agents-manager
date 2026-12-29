package promptcache_test

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
)

const compactedFixture = "testdata/codex_compacted_rollout.jsonl"

func compactedLines(t *testing.T) (string, string) {
	t.Helper()
	raw, err := os.ReadFile(compactedFixture)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	return lines[0], lines[1]
}

func TestAPostCompactionTokenCountTakesTheContextFromItsOwnTotal(t *testing.T) {
	before, after := compactedLines(t)
	u, ok := promptcache.ParseTokenCount(before)
	if !ok || u.Compacted || u.Input != 308021 || u.Cached != 307901 {
		t.Fatalf("normal record changed: %+v %v", u, ok)
	}
	u, total, ok := promptcache.ParseTokenCountWithTotal(after)
	if !ok || !u.Compacted || u.Input != 95235 || u.Cached != 0 {
		t.Fatalf("compaction record: %+v %v", u, ok)
	}
	if total.Input != 1889573186 {
		t.Fatalf("session total: %+v", total)
	}
	empty := strings.Replace(after, `"total_tokens":95235`, `"total_tokens":0`, 1)
	if u, _ := promptcache.ParseTokenCount(empty); u.Compacted || u.Input != 0 {
		t.Fatalf("empty record: %+v", u)
	}
}

func TestAJustCompactedSessionShowsItsSizeAndColdCostWithoutLookingFull(t *testing.T) {
	_, after := compactedLines(t)
	u, _ := promptcache.ParseTokenCount(after)
	ttl := int64(3600)

	just := promptcache.FromCodexUsage(u, &ttl, u.AtMs+1000)
	if just["warm"] != false || just["recache_tokens_if_cold"] != int64(95235) || just["context_used_tokens"] != int64(95235) ||
		just["context_used_pct"] != 25.1 || just["hit_ratio"] != nil || just["caching_observed"] != false {
		t.Fatalf("%+v", just)
	}
	cold := promptcache.FromCodexUsage(u, &ttl, u.AtMs+ttl*1000)
	if cold["warm"] != false || cold["recache_tokens_if_cold"] != int64(95235) {
		t.Fatalf("%+v", cold)
	}

	s := promptcache.New(portstest.NewFakeClock(0))
	found := func(context.Context) (string, bool) { return compactedFixture, true }
	if _, totals := s.RefreshLocal(t.Context(), localfs.New(), "r", "s", found); totals == nil || *totals.Context != 95235 {
		t.Fatalf("lineage context: %+v", totals)
	}
	s.SetColdRate("r", &promptcache.ColdRate{PctPerToken: 0.0001})
	if pct, _, ok := s.ColdCost("r"); !ok || pct != 9.5 {
		t.Fatal("cold cost", pct, ok)
	}
	if pct, ok := s.CodexContextPct("r"); !ok || pct != 0 {
		t.Fatal("keep-warm sees a full context right after compaction", pct, ok)
	}
	if n, ok := s.CodexContextTokens("r"); ok {
		t.Fatal("keep-warm would compact again", n)
	}
	if last, current := s.ResumedCall("r", nil, nil); last != nil || !current {
		t.Fatal(last, current)
	}
}

func TestAPostCompactionTokenCountIsNotACallToLearnFrom(t *testing.T) {
	_, after := compactedLines(t)
	call := func(at time.Time, total, used int) string {
		return strings.NewReplacer(
			"2026-12-28T16:52:07.738Z", at.Format(time.RFC3339),
			`"total_token_usage":{"input_tokens":1889573186`, `"total_token_usage":{"input_tokens":`+strconv.Itoa(total),
			`"last_token_usage":{"input_tokens":0`, `"last_token_usage":{"input_tokens":150000`,
			`"used_percent":86.0`, `"used_percent":`+strconv.Itoa(used),
		).Replace(after)
	}
	at := time.Date(2026, 12, 28, 16, 0, 0, 0, time.UTC)
	compaction := strings.Replace(after, "16:52:07.738Z", "16:01:00.000Z", 1)
	text := `{"type":"turn_context","payload":{"model":"m"}}` + "\n" + call(at, 150000, 10) + "\n" + compaction + "\n" + call(at.Add(2*time.Minute), 300000, 17) + "\n"
	path := t.TempDir() + "/r.jsonl"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	s := promptcache.New(portstest.NewFakeClock(0))
	s.RefreshLocal(t.Context(), localfs.New(), "r", "s", func(context.Context) (string, bool) { return path, true })
	if calls := s.TakeColdCalls("r"); len(calls) != 0 {
		t.Fatalf("%+v", calls)
	}
}
