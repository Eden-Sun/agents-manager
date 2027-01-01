package peers

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
)

func (d *Deps) recordPick(ctx context.Context, v view, forTrack string, found []*candidate) {
	if d.Picks == nil || v.caller == nil {
		return
	}
	req := pickrules.Request{ProjectID: v.project.ID, FromBotID: v.caller.ID, Target: "for:" + forTrack}
	if len(found) > 0 && found[0].eligible {
		req.Actual = found[0].bot.ID
	}
	for i, c := range found {
		state := pickrules.StateBusy
		switch c.status {
		case "idle", "done":
			state = pickrules.StateIdle
		case "unknown":
			state = pickrules.StateStopped
		}
		model := c.runModel
		if model == nil {
			model = c.bot.Model
		}
		in := pickrules.Candidate{ID: c.bot.ID, Name: c.bot.Name, Kind: c.bot.Kind, Model: model, Key: c.quotaKey, State: state, Tie: i,
			OnTrack: c.bot.Track != nil && *c.bot.Track == forTrack,
			OffTier: expertcluster.TierOf(c.bot.Kind, model) != expertcluster.TierOf(c.bot.Kind, c.bot.Model)}
		if !c.eligible {
			in.Excluded = pickrules.ExcludedNotEligible
			if len(c.denials) == 1 && c.denials[0] == quotaDenial {
				in.Excluded = pickrules.ExcludedQuota
			}
		}
		req.Candidates = append(req.Candidates, in)
	}
	picks := d.Picks
	pickrules.Detach(ctx, func(ctx context.Context) {
		if picks.Active(ctx) {
			picks.Record(ctx, req)
		}
	})
}
