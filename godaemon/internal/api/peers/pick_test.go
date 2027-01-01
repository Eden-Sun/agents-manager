package peers

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"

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
	pickrules.Wait()
	if len(spy.seen) != 0 {
		t.Fatalf("the user's own look is not a dispatch: %+v", spy.seen)
	}
	w.ok("mgr", "p1/peers?for=x")
	pickrules.Wait()
	if len(spy.seen) != 1 {
		t.Fatalf("%+v", spy.seen)
	}
	req := spy.seen[0]
	if req.Target != "for:x" || req.Actual != "e1" || len(req.Candidates) != 2 ||
		req.Candidates[0].Key != "claude" || req.Candidates[0].State != pickrules.StateIdle || req.Candidates[1].Excluded != pickrules.ExcludedNotEligible {
		t.Fatalf("%+v", req)
	}
}

func TestAQuotaOnlyDenialIsNotReportedAsIneligible(t *testing.T) {
	for _, c := range []struct {
		denials []string
		want    string
	}{
		{[]string{quotaDenial}, pickrules.ExcludedQuota},
		{[]string{"跨主機", quotaDenial}, pickrules.ExcludedNotEligible},
	} {
		spy := &pickSpy{}
		found := &candidate{}
		found.bot.ID = "e"
		for _, reason := range c.denials {
			found.deny(reason)
		}
		d := &Deps{Picks: spy}
		v := view{}
		v.caller = &db.Bot{}
		d.recordPick(context.Background(), v, "x", []*candidate{found})
		pickrules.Wait()
		if got := spy.seen[0].Candidates[0].Excluded; got != c.want {
			t.Errorf("%v: %s", c.denials, got)
		}
	}
}

func TestTheRecordedPickMarksTheTracksOwnBot(t *testing.T) {
	spy := &pickSpy{}
	track := "x"
	own, other := &candidate{}, &candidate{}
	own.bot.ID, other.bot.ID, own.bot.Track = "own", "other", &track
	v := view{}
	v.caller = &db.Bot{}
	(&Deps{Picks: spy}).recordPick(context.Background(), v, "x", []*candidate{own, other})
	pickrules.Wait()
	if got := spy.seen[0].Candidates; !got[0].OnTrack || got[1].OnTrack {
		t.Fatalf("%+v", got)
	}
}

func TestTheRecordedPickCarriesTheRunningModel(t *testing.T) {
	spy := &pickSpy{}
	configured, running := "claude-haiku-5-5", "claude-fable-5-2"
	turbo := &candidate{runModel: &running}
	turbo.bot.ID, turbo.bot.Kind, turbo.bot.Model = "turbo", "claude", &configured
	v := view{}
	v.caller = &db.Bot{}
	(&Deps{Picks: spy}).recordPick(context.Background(), v, "x", []*candidate{turbo})
	pickrules.Wait()
	if got := spy.seen[0].Candidates[0]; !got.OffTier || got.Model == nil || *got.Model != running {
		t.Fatalf("%+v", got)
	}
}
