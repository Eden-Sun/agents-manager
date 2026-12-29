package core

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
)

type pickSpy struct {
	on   bool
	seen []pickrules.Request
}

func (s *pickSpy) Active(context.Context) bool                   { return s.on }
func (s *pickSpy) Record(_ context.Context, r pickrules.Request) { s.seen = append(s.seen, r) }

func TestAutoDispatchIsRecordedForShadowRulesWithoutChangingTheChoice(t *testing.T) {
	e := resolveEnv(t)
	all := expertcluster.ScopeAll()
	e.f.scope = &all
	busy := member("api", false, true)
	busy.QuotaKey = "claude:cc1"
	busy.Queue = 3
	off := member("cx", true, true)
	off.ManagerUse = false
	e.f.clusters = []expertcluster.Cluster{{Name: "haiku", Members: []expertcluster.Member{busy, off, member("b", true, true)}}}

	spy := &pickSpy{}
	runtime.Load().Picks = spy
	const want = `{"cluster":"auto:cheap","cluster_idle":true,"to_agent":null,"to_bot_id":"b","to_run_id":null}`
	if code, body := e.resolve("bot:auto:cheap", asPlain); code != 200 || body != want {
		t.Fatalf("%d %s", code, body)
	}
	pickrules.Wait()
	if len(spy.seen) != 0 {
		t.Fatalf("recorded with the switch off: %+v", spy.seen)
	}
	spy.on = true
	if code, body := e.resolve("bot:auto:cheap", asPlain); code != 200 || body != want {
		t.Fatalf("%d %s", code, body)
	}
	pickrules.Wait()
	if len(spy.seen) != 1 {
		t.Fatalf("%+v", spy.seen)
	}
	req := spy.seen[0]
	got := map[string]pickrules.Candidate{}
	for _, c := range req.Candidates {
		got[c.ID] = c
	}
	if req.Actual != "b" || req.Target != "bot:auto:cheap" || req.FromBotID != "plain" || got["b"].Tie >= got["api"].Tie ||
		got["api"].Key != "claude:cc1" || got["api"].State != pickrules.StateBusy || got["cx"].Excluded != "disabled" || got["b"].Excluded != "" ||
		got["api"].Queue == nil || *got["api"].Queue != 3 || got["b"].Queue == nil || *got["b"].Queue != 0 {
		t.Fatalf("%+v", req)
	}
}

type stuckPicks struct{ release chan struct{} }

func (s stuckPicks) Active(context.Context) bool {
	<-s.release
	return false
}

func (stuckPicks) Record(context.Context, pickrules.Request) {}

func TestAStuckShadowRecordDoesNotDelayTheDispatch(t *testing.T) {
	e := resolveEnv(t)
	all := expertcluster.ScopeAll()
	e.f.scope = &all
	e.f.clusters = []expertcluster.Cluster{{Name: "haiku", Members: []expertcluster.Member{member("b", true, true)}}}
	stuck := stuckPicks{release: make(chan struct{})}
	runtime.Load().Picks = stuck
	code, body := e.resolve("bot:auto:cheap", asPlain)
	close(stuck.release)
	pickrules.Wait()
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
}
