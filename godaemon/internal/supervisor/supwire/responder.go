package supwire

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
)

type responderQuota struct {
	BotQuota
	store QuotaStore
}

var _ responder.QuotaSource = responderQuota{}

func (q responderQuota) Reading(key string) (qm.Quota, bool) { return q.store.Get(key) }

func (q responderQuota) Stale(key string) bool { return q.store.IsStale(key) }

func (q responderQuota) NoFiveHour(key string) bool { return q.store.NoFiveHour(key) }

func (w *Wiring) responderQuota() responder.QuotaSource {
	bots, err := w.cfg.botQuota()
	if err != nil {
		return nil
	}
	store, err := w.cfg.quotaStore()
	if err != nil {
		return nil
	}
	return responderQuota{BotQuota: bots, store: store}
}

type responderPrompter struct{ p Prompter }

var _ responder.Prompter = responderPrompter{}

func (r responderPrompter) PromptRelayed(ctx context.Context, botID, text, crid, sender string) (responder.PromptOut, error) {
	out, err := r.p.PromptRelayed(ctx, botID, text, crid, nil, &sender)
	return responder.PromptOut{TurnID: out.TurnID, Delivery: out.Delivery}, err
}

func (w *Wiring) responderPrompter() responder.Prompter {
	p, err := w.cfg.prompter()
	if err != nil {
		return nil
	}
	return responderPrompter{p: p}
}

type responderLogin struct{ p LoginProbe }

var _ responder.LoginProbe = responderLogin{}

func (r responderLogin) PaneShowsLoginProblem(ctx context.Context, run db.Run) *bool {
	shows, err := r.p.PaneShowsLoginProblem(ctx, run.ID)
	if err != nil {
		slog.Warn("cannot tell whether the responder pane shows a login problem", "run", run.ID, "error", err)
		return nil
	}
	return shows
}

func (w *Wiring) responderLogin() responder.LoginProbe {
	if w.cfg.Login == nil {
		return nil
	}
	p := w.cfg.Login()
	if p == nil {
		return nil
	}
	return responderLogin{p: p}
}

func responderMissing(d responder.Deps) []string {
	var out []string
	for _, part := range []struct {
		name   string
		absent bool
	}{
		{"quota store and bot quota services", d.Quota == nil},
		{"prompt orchestrator", d.Prompter == nil},
		{"login probe", d.Login == nil},
		{"responder notify config", d.Config == nil},
	} {
		if part.absent {
			out = append(out, part.name)
		}
	}
	return out
}
