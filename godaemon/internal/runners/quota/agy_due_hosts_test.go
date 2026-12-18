package quota

import (
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
)

func TestRemoteAgyHostsArePolledAtTheSlowRemoteCadenceAndLocalEveryTick(t *testing.T) {
	last := map[string]time.Time{}
	t0 := time.Date(2026, 12, 18, 19, 0, 0, 0, time.UTC)
	all := []string{"local", "m4p"}
	if got := AgyDueHosts(all, last, t0); !slices.Equal(got, all) {
		t.Fatalf("first tick = %v", got)
	}
	for tick := 1; tick*int(quotaagy.AgyPoll) < int(quotaagy.AgyRemotePoll); tick++ {
		at := t0.Add(time.Duration(tick) * quotaagy.AgyPoll)
		if got := AgyDueHosts(all, last, at); !slices.Equal(got, []string{"local"}) {
			t.Fatalf("tick %d = %v, want only local", tick, got)
		}
	}
	if got := AgyDueHosts(all, last, t0.Add(quotaagy.AgyRemotePoll)); !slices.Equal(got, all) {
		t.Fatalf("after the remote interval = %v", got)
	}
	if quotaagy.AgyRemotePoll < 5*time.Minute {
		t.Fatal("a remote pane probe opens a herdr workspace; keep it at the claude-like cadence (#2773)")
	}
}
