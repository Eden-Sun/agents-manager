package kidscache

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func i64(v int64) *int64 { return &v }

type noWindows struct{}

func (noWindows) WindowOpen(string) bool { return false }
func (noWindows) EchoOpen(string) bool   { return false }
func (noWindows) RetainRuns([]string)    {}

func annotated(kind string, run *RunView, last *cacheclock.LastTurn, now time.Time) map[string]any {
	m := map[string]any{"id": run.ID, "agent_status": run.AgentStatus}
	if run.StatusSince != nil {
		m["agent_status_since"] = *run.StatusSince
	}
	cacheclock.New(noWindows{}, portstest.NewFakeClock(now.UnixMilli())).Annotate(m, kind, last, now)
	return m
}

func k(name, status string, warm, idle *int64) Kid {
	return Kid{Name: name, Status: status, WarmSecs: warm, IdleSecs: idle}
}

func order(text string) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n")[1:] {
		out = append(out, strings.Fields(l)[0])
	}
	return out
}

func TestWarmIdleChildrenComeFirstLongestRemainingFirst(t *testing.T) {
	text := Render([]Kid{
		k("p-cold", "idle", i64(-60), i64(3660)),
		k("p-run", "working", i64(3600), i64(0)),
		k("p-warm10", "idle", i64(600), i64(3000)),
		k("p-warm50", "idle", i64(3000), i64(600)),
		k("p-off", "stopped", nil, nil),
	})
	if got := order(text); !reflect.DeepEqual(got, []string{"p-warm50", "p-warm10", "p-run", "p-cold", "p-off"}) {
		t.Fatal(got)
	}
	if !strings.Contains(text, "p-warm50  idle  cache 熱，還剩約 50 分") || !strings.Contains(text, "p-cold  idle  cache 已冷（閒置 61 分）") {
		t.Fatal(text)
	}
}

func TestCodexChildrenCountDownAndSortLikeClaude(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	kid := func(name, kind string, idleMin int) Kid {
		at := now.Add(-time.Duration(idleMin) * time.Minute).Format("2006-01-02T15:04:05.000Z")
		run := &RunView{ID: name, AgentStatus: "idle"}
		last := &cacheclock.LastTurn{Status: "completed", CompletedAt: &at}
		return NewKid(name, run, annotated(kind, run, last, now), last, now)
	}
	compactedAt := now.Add(-5 * time.Minute).Format("2006-01-02T15:04:05.000Z")
	compactedRun := &RunView{ID: "x", AgentStatus: "idle"}
	compactedLast := &cacheclock.LastTurn{Status: "completed", CompletedAt: &compactedAt, CompactedAt: &compactedAt}
	compacted := NewKid("p-compacted", compactedRun, annotated("codex", compactedRun, compactedLast, now), compactedLast, now)
	text := Render([]Kid{compacted, kid("p-codex-cold", "codex", 90), kid("p-codex-20", "codex", 40), kid("p-claude-50", "claude", 10), kid("p-codex-55", "codex", 5)})
	if got := order(text); !reflect.DeepEqual(got, []string{"p-codex-55", "p-claude-50", "p-codex-20", "p-compacted", "p-codex-cold"}) {
		t.Fatal(got)
	}
	for _, line := range []string{"claude、codex 約 60 分", "p-codex-20  idle  cache 熱，還剩約 20 分", "p-codex-cold  idle  cache 已冷（閒置 90 分）", "p-compacted  idle  cache 已冷（閒置 5 分）"} {
		if !strings.Contains(text, line) {
			t.Fatal(line, text)
		}
	}
	if strings.Contains(text, "不會冷") {
		t.Fatal(text)
	}
}

func TestNoChildrenPrintsNothing(t *testing.T) {
	if Render(nil) != "" {
		t.Fatal("non-empty")
	}
}

func TestAChildIsWarmForAnHourAfterItsLastTurn(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	run := &RunView{ID: "r-kids-cache-test", AgentStatus: "idle"}
	done := "2026-10-04T11:40:00.000Z"
	turn := &cacheclock.LastTurn{Status: "done", CompletedAt: &done}
	c := NewKid("c", run, annotated("claude", run, turn, now), turn, now)
	if c.WarmSecs == nil || *c.WarmSecs != 2400 || c.IdleSecs == nil || *c.IdleSecs != 1200 {
		t.Fatalf("%+v", c)
	}
	if g := NewKid("g", run, annotated("grok", run, turn, now), turn, now); g.WarmSecs != nil {
		t.Fatalf("%+v", g)
	}
	x := NewKid("x", run, annotated("codex", run, turn, now), turn, now)
	if x.WarmSecs == nil || *x.WarmSecs != 2400 || x.IdleSecs == nil || *x.IdleSecs != 1200 {
		t.Fatalf("%+v", x)
	}
}

func TestWarmMinutesRoundUpAndZeroIsCold(t *testing.T) {
	text := Render([]Kid{k("p-zero", "idle", i64(0), i64(3600)), k("p-61s", "idle", i64(61), i64(3539)), k("p-blk", "blocked", nil, nil), k("p-unk", "idle", nil, nil)})
	if got := order(text); !reflect.DeepEqual(got, []string{"p-61s", "p-blk", "p-zero", "p-unk"}) {
		t.Fatal(got)
	}
	for _, line := range []string{"p-61s  idle  cache 熱，還剩約 2 分", "p-zero  idle  cache 已冷（閒置 60 分）", "p-blk  blocked  停在提示上", "p-unk  idle  cache 不明"} {
		if !strings.Contains(text, line) {
			t.Fatal(text)
		}
	}
}

func TestAFutureActivityCountsAsZeroIdle(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	done := "2026-10-04T12:05:00.000Z"
	run := &RunView{ID: "r", AgentStatus: "idle"}
	last := &cacheclock.LastTurn{Status: "done", CompletedAt: &done}
	c := NewKid("c", run, annotated("claude", run, last, now), last, now)
	if c.IdleSecs == nil || *c.IdleSecs != 0 || c.WarmSecs == nil || *c.WarmSecs != 3600 {
		t.Fatalf("%+v", c)
	}
	if s := NewKid("s", nil, nil, nil, now); s.Status != "stopped" || s.WarmSecs != nil || s.IdleSecs != nil {
		t.Fatalf("%+v", s)
	}
}

func TestColdIdleChildrenComeBeforeStoppedOnes(t *testing.T) {
	if got := order(Render([]Kid{k("p-off", "stopped", nil, nil), k("p-cold", "idle", i64(-1), i64(3601))})); !reflect.DeepEqual(got, []string{"p-cold", "p-off"}) {
		t.Fatal(got)
	}
	if Render([]Kid{}) != "" {
		t.Fatal("an empty list prints nothing")
	}
}

func TestAColdCodexChildShowsWhatWakingItCosts(t *testing.T) {
	kid := func(name string, warm int64, pct float64) Kid {
		c := k(name, "idle", i64(warm), i64(7500))
		c.WakePct = &pct
		return c
	}
	text := Render([]Kid{kid("p-cold", 0, 6.6), kid("p-small", 0, 0.9), kid("p-one", 0, 1), kid("p-warm", 600, 6.6), k("p-unknown", "idle", i64(0), i64(7500))})
	for _, line := range []string{
		"p-cold  idle  cache 冷，叫醒約耗 5h 7%（閒置 125 分）\n", "p-small  idle  cache 冷，叫醒約耗 5h <1%（閒置 125 分）\n", "p-one  idle  cache 冷，叫醒約耗 5h 1%（閒置 125 分）\n",
		"p-warm  idle  cache 熱，還剩約 10 分\n", "p-unknown  idle  cache 已冷（閒置 125 分）\n",
	} {
		if !strings.Contains(text, line) {
			t.Fatal(line, text)
		}
	}
}

func TestAutoCompactionWithNoLaterCallIsCold(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	done := "2026-10-04T11:50:00.000Z"
	compacted := "2026-10-04T11:55:00.000Z"
	for _, kind := range []string{"claude", "codex"} {
		run := &RunView{ID: "r-" + kind, AgentStatus: "idle"}
		last := &cacheclock.LastTurn{Status: "completed", CompletedAt: &done, SystemCompactedAt: &compacted}
		c := NewKid("c", run, annotated(kind, run, last, now), last, now)
		if c.WarmSecs == nil || *c.WarmSecs != 0 || c.IdleSecs == nil || *c.IdleSecs != 300 {
			t.Fatalf("%s: %+v", kind, c)
		}
	}
	turnDone := "2026-10-04T11:56:00.000Z"
	run := &RunView{ID: "r-in-turn", AgentStatus: "idle"}
	last := &cacheclock.LastTurn{Status: "completed", CompletedAt: &turnDone, SystemCompactedAt: &compacted}
	if c := NewKid("c", run, annotated("claude", run, last, now), last, now); c.WarmSecs == nil || *c.WarmSecs != 3360 {
		t.Fatalf("a call after the compaction keeps the countdown: %+v", c)
	}
}

func TestPromptCacheExpiryDecidesWarmthWhenItIsThere(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	done := "2026-10-04T11:50:00.000Z"
	last := &cacheclock.LastTurn{Status: "completed", CompletedAt: &done}
	run := &RunView{ID: "r-pc", AgentStatus: "idle"}
	base := func(pc map[string]any) map[string]any {
		m := annotated("claude", run, last, now)
		m["prompt_cache"] = pc
		return m
	}
	exp := now.Add(7 * time.Minute).Unix()
	cases := []struct {
		name string
		pc   map[string]any
		want int64
	}{
		{"five-minute ttl still hot", map[string]any{"warm": true, "expires_at": exp}, 420},
		{"milliseconds accepted", map[string]any{"warm": true, "expires_at": exp * 1000}, 420},
		{"claude says cold", map[string]any{"warm": false, "expires_at": exp}, 0},
		{"expired before now", map[string]any{"warm": true, "expires_at": now.Add(-time.Minute).Unix()}, 0},
	}
	for _, c := range cases {
		k := NewKid("c", run, base(c.pc), last, now)
		if k.WarmSecs == nil || *k.WarmSecs != c.want {
			t.Fatalf("%s: %+v", c.name, k)
		}
	}
}

func TestPromptCacheCountsIdleFromItsOwnCall(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	recent := "2026-10-04T11:55:00.000Z"
	last := &cacheclock.LastTurn{Status: "completed", CompletedAt: &recent}
	run := &RunView{ID: "r-codex-pc", AgentStatus: "idle"}
	m := annotated("codex", run, last, now)
	m["prompt_cache"] = map[string]any{"warm": true, "expires_at": now.Add(-2 * time.Hour).Unix(), "ttl_secs": int64(3600)}
	k := NewKid("c", run, m, last, now)
	if k.IdleSecs == nil || *k.IdleSecs != 3*3600 || k.WarmSecs == nil || *k.WarmSecs != 0 {
		t.Fatalf("%+v", k)
	}
}

func TestKidsListAndAnnotatedRunAgreeAfterEachKindOfCompaction(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	done := "2026-10-04T11:50:00.000Z"
	compacted := "2026-10-04T11:55:00.000Z"
	status := `{"prompt_cache":{"warm":true,"ttl":"1h","expires_at":` + strconv.FormatInt(now.Unix()+600, 10) + `}}`
	for name, last := range map[string]*cacheclock.LastTurn{
		"manual": {Status: "completed", CompletedAt: &done, CompactedAt: &compacted, CompactCommand: true},
		"warm":   {Status: "completed", CompletedAt: &done, CompactedAt: &compacted},
		"system": {Status: "completed", CompletedAt: &done, SystemCompactedAt: &compacted},
	} {
		run := &RunView{ID: "r-" + name, AgentStatus: "idle"}
		m := map[string]any{"id": run.ID, "agent_status": run.AgentStatus, "status_json": status}
		cacheclock.New(noWindows{}, portstest.NewFakeClock(now.UnixMilli())).Annotate(m, "claude", last, now)
		pc, _ := m["prompt_cache"].(map[string]any)
		c := NewKid("c", run, m, last, now)
		if m["cache_compacted"] != true || pc == nil || pc["warm"] != false || c.WarmSecs == nil || *c.WarmSecs != 0 {
			t.Fatalf("%s: run=%v pc=%v kid=%+v", name, m["cache_compacted"], pc, c)
		}
	}
}
