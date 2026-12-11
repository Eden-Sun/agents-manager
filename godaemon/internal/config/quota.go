package config

import "context"

type QuotaClaudeCfg struct {
	NoFiveHour []string          `toml:"no_five_hour,omitempty"`
	PlanLabel  map[string]string `toml:"plan_label,omitempty"`
}

type QuotaCfg struct {
	Claude QuotaClaudeCfg `toml:"claude"`
}

func (r *Reader) QuotaFresh(ctx context.Context) QuotaCfg {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() == nil {
		r.refreshHotSectionsLocked(ctx)
	}
	return cloneQuotaCfg(r.cfg.Quota)
}

func cloneQuotaCfg(q QuotaCfg) QuotaCfg {
	out := QuotaCfg{Claude: QuotaClaudeCfg{NoFiveHour: append([]string(nil), q.Claude.NoFiveHour...)}}
	if q.Claude.PlanLabel != nil {
		out.Claude.PlanLabel = make(map[string]string, len(q.Claude.PlanLabel))
		for k, v := range q.Claude.PlanLabel {
			out.Claude.PlanLabel[k] = v
		}
	}
	return out
}
