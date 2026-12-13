package peers

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (w *world) agentAsks() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, a := range w.asked {
		if strings.HasPrefix(a, "agent ") {
			out = append(out, a)
		}
	}
	return out
}

func TestATrackQueryAsksHerdrOnlyAboutTheCandidatesAndOnce(t *testing.T) {
	w := newWorld(t)
	w.bot("mgr", "manager", "")
	w.bot("e", "executor", "")
	w.run("mgr", "idle")
	w.run("e", "idle")
	w.exec("UPDATE runs SET herdr_session='main', pane_id='w1:'||bot_id")
	w.fence = &ports.HostFence{HostID: "local", Generation: 1}
	w.agent = func(_ context.Context, pane string) (*ports.HerdrAgentInfo, error) {
		return &ports.HerdrAgentInfo{PaneID: pane, Status: "idle"}, nil
	}
	if c := w.pick(w.ok("user", "p1/peers?for=x"), "candidates", "e"); c["eligible"] == nil {
		t.Fatal(c)
	}
	if got := strings.Join(w.agentAsks(), ","); got != "agent main w1:e" {
		t.Errorf("herdr was asked %q; only the candidate's pane, once", got)
	}
}

func TestThePanesOfAllPeersAreAskedTogether(t *testing.T) {
	w := newWorld(t)
	members := []string{"a", "b", "c"}
	for _, id := range members {
		w.bot(id, "executor", "")
		w.run(id, "working")
	}
	w.exec("UPDATE runs SET herdr_session='main', pane_id='w1:'||bot_id")
	w.fence = &ports.HostFence{HostID: "local", Generation: 1}
	var mu sync.Mutex
	waiting := 0
	all := make(chan struct{})
	w.agent = func(ctx context.Context, pane string) (*ports.HerdrAgentInfo, error) {
		mu.Lock()
		waiting++
		if waiting == len(members) {
			close(all)
		}
		ready := all
		mu.Unlock()
		select {
		case <-ready:
			return &ports.HerdrAgentInfo{PaneID: pane, Status: "done"}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	for _, path := range []string{"p1/peers", "p1/peers?for=x"} {
		mu.Lock()
		waiting, all = 0, make(chan struct{})
		mu.Unlock()
		key := "peers"
		if strings.Contains(path, "for=") {
			key = "candidates"
		}
		out := w.ok("user", path)
		for _, id := range members {
			p := w.pick(out, key, id)
			if strings.Contains(path, "for=") {
				if !strings.Contains(reasons(p), "閒著") {
					t.Errorf("%s %s: a slow pane held the others back: %v", path, id, p)
				}
				continue
			}
			if p["agent_status"] != "done" {
				t.Errorf("%s %s: a slow pane held the others back: %v", path, id, p)
			}
		}
	}
}
