package controller

import (
	"context"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func (c *Controller) ApplyQuotaPolicy(ctx context.Context) (bool, error) {
	sup, err := store.GetOrInit(ctx, c.d.Store)
	if err != nil {
		return false, &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
	}
	if sup.BotID == nil {
		return false, nil
	}
	q := c.managerQuota(ctx, sup.Identity)
	liveness, err := store.ManagerLiveness(ctx, c.d.Store, *sup.BotID)
	if err != nil {
		return false, &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
	}
	d := policy.Decide(*sup, q, liveness, c.now())
	switch d.Kind {
	case policy.DecisionDefer:
		c.d.Log.Debug("supervisor model switch deferred: manager is mid-turn", "model", d.Model, "liveness", liveness)
	case policy.DecisionWaitQuota:
		_ = store.SetQuotaReset(ctx, c.d.Store, d.ResetAt)
		detail := "cc0 的 5 小時／7 天額度見底，兩個候選共用同一份，等額度恢復"
		if d.ResetAt != nil {
			detail = "cc0 的 5 小時／7 天額度見底，兩個候選共用同一份，等 " + *d.ResetAt + " 恢復"
		}
		_ = store.SetStatus(ctx, c.d.Store, "waiting_quota", &detail)
		c.d.Log.Warn("supervisor waiting for the shared claude quota", "reset_at", optAny(d.ResetAt))
		c.emit("supervisor_changed", map[string]any{"status": "waiting_quota", "quota_reset_at": optAny(d.ResetAt)})
	case policy.DecisionResume:
		_ = store.SetQuotaReset(ctx, c.d.Store, nil)
		detail := "額度已恢復"
		_ = store.SetStatus(ctx, c.d.Store, "", &detail)
		c.d.Log.Info("supervisor quota wait is over")
		c.emit("supervisor_changed", map[string]any{"status": "resumed"})
	case policy.DecisionSwitchTo:
		return c.d.Switch.SwitchSupervisorCandidate(ctx, d.Model, d.Reason, d.ResetAt)
	case policy.DecisionKeep:
	}
	return false, nil
}

func (c *Controller) managerQuota(ctx context.Context, identity string) *quota.Quota {
	host := quota.LocalHost
	id := identity
	base, err := c.d.Quota.QuotaBaseForHost(ctx, host, "claude", &id)
	if err != nil {
		c.d.Log.Warn("cannot resolve the manager's quota key", "error", err)
		return nil
	}
	q, err := c.d.Quota.QuotaReading(ctx, quota.QuotaKey(host, base))
	if err != nil {
		c.d.Log.Warn("cannot read the manager's quota", "error", err)
		return nil
	}
	return q
}

func (c *Controller) QuotaResetAt(ctx context.Context, identity string) *string {
	q := c.managerQuota(ctx, identity)
	if q == nil {
		return nil
	}
	var best *string
	for _, w := range []*quota.Window{q.FiveHour, q.SevenDay, q.Fable} {
		if w == nil || w.ResetsAt == nil {
			continue
		}
		if best == nil || policy.CmpTS(*w.ResetsAt, *best) < 0 {
			best = w.ResetsAt
		}
	}
	return best
}

type ClassifyFailures struct{ n atomic.Uint32 }

func (f *ClassifyFailures) Load() uint32 { return f.n.Load() }

func (c *Controller) NoteClassifyResult(f *ClassifyFailures, err error) {
	if err == nil {
		f.n.Store(0)
		return
	}
	failures := f.n.Add(1)
	c.d.Log.Warn("inbox 事件分不到角色（roles::classify 失敗）：這些事件不會被送出，也不會累積重送次數", "error", err, "consecutive", failures)
}

func (c *Controller) Current(ctx context.Context, generation int64) (bool, error) {
	sup, err := store.GetOrInit(ctx, c.d.Store)
	if err != nil {
		return false, err
	}
	return sup.Generation == generation, nil
}

func (c *Controller) IsManager(ctx context.Context, botID string) bool {
	r, err := store.RoleOfBot(ctx, c.d.Store, botID)
	return err == nil && r != nil
}
