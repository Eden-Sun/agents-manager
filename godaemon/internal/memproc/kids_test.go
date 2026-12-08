package memproc

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
)

func i64(v int64) *int64 { return &v }

func TestWarmIdleChildrenComeFirstLongestRemainingFirst(t *testing.T) {
	text := RenderKids([]Kid{
		{Name: "p-cold", Status: "idle", WarmSecs: i64(-60), IdleSecs: i64(3660)},
		{Name: "p-run", Status: "working", WarmSecs: i64(3600), IdleSecs: i64(0)},
		{Name: "p-warm10", Status: "idle", WarmSecs: i64(600), IdleSecs: i64(3000)},
		{Name: "p-warm50", Status: "idle", WarmSecs: i64(3000), IdleSecs: i64(600)},
		{Name: "p-off", Status: "stopped"},
	})
	if got := kidOrder(text); !reflect.DeepEqual(got, []string{"p-warm50", "p-warm10", "p-run", "p-cold", "p-off"}) {
		t.Fatalf("order %v\n%s", got, text)
	}
	if !strings.Contains(text, "p-warm50  idle  cache 熱，還剩約 50 分") {
		t.Fatal(text)
	}
	if !strings.Contains(text, "p-cold  idle  cache 已冷（閒置 61 分）") {
		t.Fatal(text)
	}
}

func TestAnIdleCodexChildNeverCoolsAndComesFirst(t *testing.T) {
	text := RenderKids([]Kid{
		{Name: "p-warm50", Status: "idle", WarmSecs: i64(3000), IdleSecs: i64(600)},
		{Name: "p-codex", Status: "idle", IdleSecs: i64(9000), NeverCools: true},
	})
	if got := kidOrder(text); !reflect.DeepEqual(got, []string{"p-codex", "p-warm50"}) {
		t.Fatalf("order %v", got)
	}
	if !strings.Contains(text, "p-codex  idle  cache 熱（codex 不會冷）") {
		t.Fatal(text)
	}
}

func TestNoChildrenPrintsNothing(t *testing.T) {
	if RenderKids(nil) != "" {
		t.Fatal("empty input must render nothing")
	}
}

func TestAChildIsWarmForAnHourAfterItsLastTurn(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	completed := "2026-10-04T11:40:00.000Z"
	last := &cacheclock.LastTurn{Status: "done", CompletedAt: &completed}
	run := func() *RunView { return &RunView{ID: "r-kids-cache-test", AgentStatus: "idle"} }

	c := MakeKid("c", "claude", run(), last, nil, now)
	if c.WarmSecs == nil || *c.WarmSecs != 2400 || c.IdleSecs == nil || *c.IdleSecs != 1200 {
		t.Fatalf("claude: %+v", c)
	}
	g := MakeKid("g", "grok", run(), last, nil, now)
	if g.WarmSecs != nil {
		t.Fatalf("grok has no ttl: %+v", g)
	}
	x := MakeKid("x", "codex", run(), last, nil, now)
	if x.WarmSecs != nil || x.IdleSecs == nil || *x.IdleSecs != 1200 || !x.NeverCools {
		t.Fatalf("codex: %+v", x)
	}
}

func kidOrder(text string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n")[1:] {
		if f := strings.Fields(l); len(f) > 0 {
			out = append(out, f[0])
		}
	}
	return out
}
