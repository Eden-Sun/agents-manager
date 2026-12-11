package runwire

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type QuotaPusher interface {
	SpawnQuotaPush(ctx context.Context, host, base string, bucket, until *string, quotaKey string)
}

type QuotaPushClearer interface {
	ClearQuota(quotaKey string)
}

type QuotaAccess struct {
	Mode       ports.Mode
	Store      *qm.Store
	Ids        qm.Identities
	Push       QuotaPusher
	Cleared    QuotaPushClearer
	NoFiveHour func(key string) bool
}

var _ ports.QuotaAccess = (*QuotaAccess)(nil)

func (a *QuotaAccess) PortMode() ports.Mode {
	if a == nil {
		return ports.ModeReplay
	}
	return a.Mode
}

func quotaUnwired(what string) error {
	return ports.NewPortError(ports.PortUnavailable, "quota access: "+what+" is not wired")
}

func (a *QuotaAccess) store() error {
	if a == nil || a.Store == nil {
		return quotaUnwired("the quota store")
	}
	return nil
}

func (a *QuotaAccess) ResolveKey(ctx context.Context, host, provider string, identity *string) (ports.QuotaKey, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if a == nil || a.Ids == nil {
		return "", quotaUnwired("the identity source")
	}
	base, err := qm.ResolveQuotaBase(a.Ids, host, provider, identity)
	if err != nil {
		return "", ports.NewPortError(ports.PortUnavailable, err.Error())
	}
	return qm.QuotaKey(host, base), nil
}

func (a *QuotaAccess) Snapshot(ctx context.Context, key ports.QuotaKey) (*ports.QuotaSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := a.store(); err != nil {
		return nil, err
	}
	q, ok := a.Store.Get(key)
	if !ok {
		return nil, nil
	}
	out := snapshotOf(q)
	return &out, nil
}

func (a *QuotaAccess) StoreSnapshot(ctx context.Context, key ports.QuotaKey, snapshot ports.QuotaSnapshot) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	host, base, cut := strings.Cut(key, "/")
	switch {
	case cut && (host == "" || base == ""):
		return ports.NewPortError(ports.PortInvalidInput, "invalid quota key `"+key+"`")
	case !cut && key == "":
		return ports.NewPortError(ports.PortInvalidInput, "quota key cannot be empty")
	case !cut:
		host, base = hosts.LocalHost, key
	}
	if err := a.store(); err != nil {
		return err
	}
	if hit := snapshot.LimitHit; hit != nil {
		fiveHour := hit.Bucket != nil && *hit.Bucket == "five_hour"
		switch {
		case a.Push == nil:
			return quotaUnwired("the limit-hit push")
		case fiveHour && a.NoFiveHour == nil:
			return quotaUnwired("the no_five_hour rule")
		}
		if !(fiveHour && a.NoFiveHour(key)) {
			a.Push.SpawnQuotaPush(ctx, host, base, hit.Bucket, hit.Until, key)
		}
	}
	a.Store.Set(host, base, quotaOf(snapshot))
	return nil
}

func (a *QuotaAccess) RecordLimitHit(ctx context.Context, key ports.QuotaKey, hit ports.LimitHit) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := a.store(); err != nil {
		return err
	}
	host, base := splitKey(key)
	a.Store.RestoreLimitHit(host, base, qm.LimitHit{Message: hit.Message, Until: hit.Until, At: hit.At, Bucket: hit.Bucket})
	return nil
}

func (a *QuotaAccess) ClearLimit(ctx context.Context, key ports.QuotaKey) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := a.store(); err != nil {
		return err
	}
	if a.Cleared == nil {
		return quotaUnwired("the limit-cleared push")
	}
	host, base := splitKey(key)
	a.Store.ClearLimitHit(host, base)
	a.Cleared.ClearQuota(key)
	return nil
}

func splitKey(key string) (string, string) {
	if host, base, ok := strings.Cut(key, "/"); ok {
		return host, base
	}
	return hosts.LocalHost, key
}

func windowOut(w *qm.Window) *ports.Window {
	if w == nil {
		return nil
	}
	return &ports.Window{UsedPct: w.UsedPct, ResetsAt: w.ResetsAt, ObservedAt: w.ObservedAt}
}

func windowIn(w *ports.Window) *qm.Window {
	if w == nil {
		return nil
	}
	return &qm.Window{UsedPct: w.UsedPct, ResetsAt: w.ResetsAt, ObservedAt: w.ObservedAt}
}

func snapshotOf(q qm.Quota) ports.QuotaSnapshot {
	out := ports.QuotaSnapshot{
		FiveHour:          windowOut(q.FiveHour),
		SevenDay:          windowOut(q.SevenDay),
		Fable:             windowOut(q.Fable),
		ArgonWeekly:       windowOut(q.ArgonWeekly),
		ClaudeGPTFiveHour: windowOut(q.ClaudeGPTFiveHour),
		ClaudeGPTWeekly:   windowOut(q.ClaudeGPTWeekly),
		Plan:              q.Plan,
		UpdatedAt:         q.UpdatedAt,
		Source:            q.Source,
		Account:           q.Account,
		Host:              q.Host,
	}
	if rc := q.ResetCredits; rc != nil {
		credits := make([]ports.ResetCredit, len(rc.Credits))
		for i, c := range rc.Credits {
			credits[i] = ports.ResetCredit(c)
		}
		out.ResetCredits = &ports.ResetCredits{Available: rc.Available, Title: rc.Title, ExpiresAt: rc.ExpiresAt, Credits: credits}
	}
	if h := q.LimitHit; h != nil {
		out.LimitHit = &ports.LimitHit{Message: h.Message, Until: h.Until, At: h.At, Bucket: h.Bucket}
	}
	return out
}

func quotaOf(s ports.QuotaSnapshot) qm.Quota {
	out := qm.Quota{
		FiveHour:          windowIn(s.FiveHour),
		SevenDay:          windowIn(s.SevenDay),
		Fable:             windowIn(s.Fable),
		ArgonWeekly:       windowIn(s.ArgonWeekly),
		ClaudeGPTFiveHour: windowIn(s.ClaudeGPTFiveHour),
		ClaudeGPTWeekly:   windowIn(s.ClaudeGPTWeekly),
		Plan:              s.Plan,
		UpdatedAt:         s.UpdatedAt,
		Source:            s.Source,
		Account:           s.Account,
		Host:              s.Host,
	}
	if rc := s.ResetCredits; rc != nil {
		credits := make([]qm.ResetCredit, len(rc.Credits))
		for i, c := range rc.Credits {
			credits[i] = qm.ResetCredit(c)
		}
		out.ResetCredits = &qm.ResetCredits{Available: rc.Available, Title: rc.Title, ExpiresAt: rc.ExpiresAt, Credits: credits}
	}
	if h := s.LimitHit; h != nil {
		out.LimitHit = &qm.LimitHit{Message: h.Message, Until: h.Until, At: h.At, Bucket: h.Bucket}
	}
	return out
}

type CurrentFences interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
}

type QuotaHosts struct {
	Fences CurrentFences
}

var _ qm.Hosts = QuotaHosts{}

func (h QuotaHosts) IsCurrent(f *qm.Fence) bool {
	if f == nil {
		return true
	}
	cur, err := h.Fences.CurrentFence(context.Background(), f.Host)
	return err == nil && cur != nil && cur.Generation == f.Generation
}
