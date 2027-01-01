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

func PickCandidates(members []expertcluster.Member, track *string) []pickrules.Candidate {
	ordered := slices.Clone(members)
	slices.SortStableFunc(ordered, func(a, b expertcluster.Member) int {
		_, ra := memberState(a)
		_, rb := memberState(b)
		if ra != rb {
			return ra - rb
		}
		return expertcluster.CompareMembers(a, b, track)
	})
	out := make([]pickrules.Candidate, len(ordered))
	for i, m := range ordered {
		state, _ := memberState(m)
		queue := m.Queue
		c := pickrules.Candidate{ID: m.ID, Name: m.Name, Kind: m.Kind, Model: m.PickModel(), Key: m.QuotaKey, State: state, Tie: i, Queue: &queue, Judged: true, OnTrack: m.OnTrack(track), OffTier: m.OffTier()}
		switch {
		case !m.ManagerUse:
			c.Excluded = pickrules.ExcludedDisabled
		case m.QuotaBlocked:
			c.Excluded = m.BlockDrop
		}
		out[i] = c
	}
	return out
}

func recordPickRow(ctx context.Context, rt *Runtime, sender, project, target, actual string, members []expertcluster.Member, track *string) {
	if !rt.Picks.Active(ctx) {
		return
	}
	req := pickrules.Request{ProjectID: project, FromBotID: sender, Target: target, Actual: actual}
	for _, c := range PickCandidates(members, track) {
		if c.ID == sender {
			continue
		}
		if c.Excluded == "" && rt.Policy.PromptAllowed(ctx, sender, c.ID, relay.AdmitNewRequest) != nil {
			c.Excluded = pickrules.ExcludedNotAllowed
		}
		req.Candidates = append(req.Candidates, c)
	}
	rt.Picks.Record(ctx, req)
}
