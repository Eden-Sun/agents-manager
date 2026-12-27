package quota

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type quickClock struct {
	ports.Clock
	now   time.Time
	waits []time.Duration
}

func (c *quickClock) Now() time.Time { return c.now }

func (c *quickClock) After(d time.Duration) <-chan time.Time {
	c.waits = append(c.waits, d)
	ch := make(chan time.Time, 1)
	ch <- c.now
	return ch
}

type needStub struct {
	coldStub
	need map[string]bool
}

func (n needStub) NeedsColdSamples(key, model string) bool { return n.need[key+" "+model] }

type backfillEnv struct {
	t     *testing.T
	dir   string
	clock *quickClock
	store needStub
	b     ColdBackfill
	uses  []CodexHomeUse
}

func newBackfillEnv(t *testing.T) *backfillEnv {
	e := &backfillEnv{t: t, dir: t.TempDir(), clock: &quickClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}, store: needStub{coldStub{}, map[string]bool{"codex m": true}}}
	e.uses = []CodexHomeUse{{Home: e.home("a"), Key: "codex", Model: "m"}}
	e.b = ColdBackfill{Clock: e.clock, Files: localfs.New(), Store: e.store, Homes: func(context.Context) ([]CodexHomeUse, bool, error) { return e.uses, true, nil }}
	return e
}

func (e *backfillEnv) home(name string) string { return filepath.Join(e.dir, name) }

func (e *backfillEnv) rollout(home, day, name string, age time.Duration, tokens int, filler int) string {
	e.t.Helper()
	dir := filepath.Join(e.home(home), "sessions", day)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		e.t.Fatal(err)
	}
	at := e.clock.now.Add(-age)
	event := func(after time.Duration, total, input, cached, pct int) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d},"last_token_usage":{"input_tokens":%d,"cached_input_tokens":%d},"model_context_window":400000},"rate_limits":{"limit_id":"codex","plan_type":"plus","primary":{"used_percent":%d,"window_minutes":300,"resets_at":%d}}}}`,
			at.Add(after).Format(time.RFC3339), total, input, cached, pct, at.Add(time.Hour).Unix()) + "\n"
	}
	text := strings.Repeat(`{"type":"filler"}`+"\n", filler) + `{"type":"turn_context","payload":{"model":"m"}}` + "\n" +
		event(0, tokens, tokens, 0, 10) + `{"big":"` + strings.Repeat("x", 3<<20) + "\"}\n" + event(time.Minute, tokens*2, tokens, tokens-1, 17)
	path := filepath.Join(dir, "rollout-"+name+".jsonl")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		e.t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		e.t.Fatal(err)
	}
	return path
}

func (e *backfillEnv) learned(key string) []int64 {
	var out []int64
	for _, s := range e.store.coldStub[key] {
		out = append(out, s.Uncached)
	}
	return out
}

func (e *backfillEnv) want(key string, tokens ...int64) {
	e.t.Helper()
	if got := e.learned(key); fmt.Sprint(got) != fmt.Sprint(tokens) {
		e.t.Fatalf("%s learned %v, want %v", key, got, tokens)
	}
}

func TestTheBackfillReadsRecentRolloutsNewestFirstWhateverDayTheyStarted(t *testing.T) {
	e := newBackfillEnv(t)
	e.rollout("a", "2026/10/02", "long-session", time.Hour, 200_000, 0)
	e.rollout("a", "2026/12/20", "other", 48*time.Hour, 100_000, 0)
	e.rollout("a", "2026/12/01", "stale", 15*24*time.Hour, 300_000, 0)
	target := e.rollout("elsewhere", "2026/12/20", "linked", time.Hour, 400_000, 0)
	if err := os.Symlink(target, filepath.Join(e.home("a"), "sessions/2026/12/20/rollout-link.jsonl")); err != nil {
		t.Fatal(err)
	}
	e.b.Run(t.Context())
	e.want("codex", 200_000, 100_000)
	if e.clock.waits[0] != coldBackfillDelay || len(e.clock.waits) < 6 {
		t.Fatal("no pauses between the reads", e.clock.waits)
	}
}

func TestTheBackfillIsSkippedWhenEveryModelHasEnoughSamples(t *testing.T) {
	e := newBackfillEnv(t)
	e.rollout("a", "2026/12/20", "one", time.Hour, 100_000, 0)
	e.store.need["codex m"] = false
	e.b.Run(t.Context())
	e.want("codex")
}

func TestTheBackfillNeedsOneAccountPerHome(t *testing.T) {
	e := newBackfillEnv(t)
	e.rollout("a", "2026/12/20", "one", time.Hour, 100_000, 0)
	e.rollout("b", "2026/12/20", "two", time.Hour, 200_000, 0)
	base := e.uses
	e.store.need["codex:co1 m"] = true
	run := func(uses ...CodexHomeUse) {
		clear(e.store.coldStub)
		e.uses = append(base[:1:1], uses...)
		e.b.Run(t.Context())
	}
	run(CodexHomeUse{Home: e.home("b"), Key: "codex:co1", Model: "m"})
	e.want("codex", 100_000)
	e.want("codex:co1", 200_000)
	run(CodexHomeUse{Home: e.home("a"), Key: "codex:co1", Model: "m"})
	e.want("codex")
	e.want("codex:co1")
	run(CodexHomeUse{Home: e.home("b"), Key: "codex"})
	e.want("codex")
	if err := os.Symlink(e.home("a"), e.home("alias")); err != nil {
		t.Fatal(err)
	}
	run(CodexHomeUse{Home: e.home("alias"), Key: "codex:co1", Model: "m"})
	e.want("codex")
}

func TestTheBackfillStopsAtItsByteLimitAndReadsTheEndOfALargeFile(t *testing.T) {
	e := newBackfillEnv(t)
	e.b.MaxBytes = 4 << 20
	e.rollout("a", "2026/12/20", "large", time.Hour, 100_000, 200_000)
	e.rollout("a", "2026/12/20", "older", 2*time.Hour, 200_000, 0)
	e.b.Run(t.Context())
	e.want("codex", 100_000)
}

func TestTheBackfillWaitsForTheToolsAndRunsOnce(t *testing.T) {
	e := newBackfillEnv(t)
	e.rollout("a", "2026/12/20", "one", time.Hour, 100_000, 0)
	calls := 0
	e.b.Homes = func(context.Context) ([]CodexHomeUse, bool, error) {
		calls++
		if calls == 1 {
			return nil, false, errors.New("busy")
		}
		return e.uses, calls == 3, nil
	}
	e.b.Run(t.Context())
	e.want("codex", 100_000)
	if calls != 3 {
		t.Fatal(calls)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	clear(e.store.coldStub)
	e.clock.waits = nil
	e.b.once(ctx, e.uses)
	e.want("codex")
}
