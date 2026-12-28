package core

import (
	"context"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

func memberState(m expertcluster.Member) (string, int) {
	switch {
	case m.Running && m.Idle:
		return pickrules.StateIdle, 0
	case !m.Active:
		return pickrules.StateStopped, 1
	}
	return pickrules.StateBusy, 2
}

func recordAutoPick(ctx context.Context, rt *Runtime, sender, project, target string, reply map[string]any, members []expertcluster.Member, track *string) {
	if rt.Picks == nil {
		return
	}
	actual, _ := reply["to_bot_id"].(string)
	ordered := slices.Clone(members)
	pickrules.Detach(ctx, func(ctx context.Context) {
		recordPickRow(ctx, rt, sender, project, target, actual, ordered, track)
	})
}

func recordPickRow(ctx context.Context, rt *Runtime, sender, project, target, actual string, ordered []expertcluster.Member, track *string) {
	if !rt.Picks.Active(ctx) {
		return
	}
	slices.SortStableFunc(ordered, func(a, b expertcluster.Member) int {
		_, ra := memberState(a)
		_, rb := memberState(b)
		if ra != rb {
			return ra - rb
		}
		return expertcluster.CompareMembers(a, b, track)
	})
	req := pickrules.Request{ProjectID: project, Target: target, Actual: actual}
	for i, m := range ordered {
		if m.ID == sender {
			continue
		}
		state, _ := memberState(m)
		c := pickrules.Candidate{ID: m.ID, Name: m.Name, Kind: m.Kind, Model: m.Model, Key: m.QuotaKey, State: state, Tie: i}
		switch {
		case !m.ManagerUse:
			c.Excluded = pickrules.ExcludedDisabled
		case m.QuotaBlocked:
			c.Excluded = pickrules.ExcludedQuota
		case rt.Policy.PromptAllowed(ctx, sender, m.ID, relay.AdmitNewRequest) != nil:
			c.Excluded = pickrules.ExcludedNotAllowed
		}
		req.Candidates = append(req.Candidates, c)
	}
	rt.Picks.Record(ctx, req)
}
