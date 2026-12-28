package peers

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
)

type pickSpy struct{ seen []pickrules.Request }

func (*pickSpy) Active(context.Context) bool                     { return true }
func (s *pickSpy) Record(_ context.Context, r pickrules.Request) { s.seen = append(s.seen, r) }

func TestAManagersCandidatePickIsRecordedForShadowRules(t *testing.T) {
	w := newWorld(t)
	spy := &pickSpy{}
	d := w.deps
	d.Picks = spy
	Configure(d)
	w.bot("mgr", "manager", "")
	w.bot("e1", "executor", "")
	w.bot("e2", "executor", "manager_use=0")
	w.run("e1", "idle")
	w.ok("user", "p1/peers?for=x")
	if len(spy.seen) != 0 {
		t.Fatalf("the user's own look is not a dispatch: %+v", spy.seen)
	}
	w.ok("mgr", "p1/peers?for=x")
	if len(spy.seen) != 1 {
		t.Fatalf("%+v", spy.seen)
	}
	req := spy.seen[0]
	if req.Target != "for:x" || req.Actual != "e1" || len(req.Candidates) != 2 ||
		req.Candidates[0].Key != "claude" || req.Candidates[0].State != pickrules.StateIdle || req.Candidates[1].Excluded == "" {
		t.Fatalf("%+v", req)
	}
}
