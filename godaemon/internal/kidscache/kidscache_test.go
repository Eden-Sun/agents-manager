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

func TestAnIdleCodexChildNeverCoolsAndComesFirst(t *testing.T) {
	codex := k("p-codex", "idle", nil, i64(9000))
	codex.NeverCools = true
	text := Render([]Kid{k("p-warm50", "idle", i64(3000), i64(600)), codex})
	if got := order(text); !reflect.DeepEqual(got, []string{"p-codex", "p-warm50"}) {
		t.Fatal(got)
	}
	if !strings.Contains(text, "p-codex  idle  cache 熱（codex 不會冷）") {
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
	if x.WarmSecs != nil || x.IdleSecs == nil || *x.IdleSecs != 1200 || !x.NeverCools {
		t.Fatalf("%+v", x)
	}
}
