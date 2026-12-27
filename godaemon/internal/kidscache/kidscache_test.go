package kidscache

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
)

func i64(v int64) *int64 { return &v }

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
		return NewKid(name, kind, &RunView{ID: name, AgentStatus: "idle"}, &cacheclock.LastTurn{Status: "completed", CompletedAt: &at}, nil, now)
	}
	compactedAt := now.Add(-5 * time.Minute).Format("2006-01-02T15:04:05.000Z")
	compacted := NewKid("p-compacted", "codex", &RunView{ID: "x", AgentStatus: "idle"}, &cacheclock.LastTurn{Status: "completed", CompletedAt: &compactedAt, CompactedAt: &compactedAt}, nil, now)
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
	c := NewKid("c", "claude", run, turn, nil, now)
	if c.WarmSecs == nil || *c.WarmSecs != 2400 || c.IdleSecs == nil || *c.IdleSecs != 1200 {
		t.Fatalf("%+v", c)
	}
	if g := NewKid("g", "grok", run, turn, nil, now); g.WarmSecs != nil {
		t.Fatalf("%+v", g)
	}
	x := NewKid("x", "codex", run, turn, nil, now)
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
	c := NewKid("c", "claude", &RunView{ID: "r", AgentStatus: "idle"}, &cacheclock.LastTurn{Status: "done", CompletedAt: &done}, nil, now)
	if c.IdleSecs == nil || *c.IdleSecs != 0 || c.WarmSecs == nil || *c.WarmSecs != 3600 {
		t.Fatalf("%+v", c)
	}
	if s := NewKid("s", "claude", nil, nil, nil, now); s.Status != "stopped" || s.WarmSecs != nil || s.IdleSecs != nil {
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
