package supwire

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
)

type PortQuotaOps struct{ q *Quota }

func NewPortQuotaOps(q *Quota) *PortQuotaOps { return &PortQuotaOps{q: q} }

var _ ports.SupervisorQuotaOps = (*PortQuotaOps)(nil)

func (p *PortQuotaOps) PortMode() ports.Mode { return p.q.src.mode() }

func (p *PortQuotaOps) TryLimitHitForBot(ctx context.Context, botID ports.BotID) (*ports.LimitHit, error) {
	hit, err := p.q.TryLimitHitForBot(ctx, botID)
	return portLimitHit(hit), err
}

func (p *PortQuotaOps) NextResetForBot(ctx context.Context, botID ports.BotID) (*string, error) {
	return p.q.NextResetForBot(ctx, botID)
}

func (p *PortQuotaOps) BillingIdentity(ctx context.Context, botID ports.BotID) (*string, error) {
	return p.q.BillingIdentity(ctx, botID)
}

func (p *PortQuotaOps) QuotaBaseForHost(ctx context.Context, host ports.HostID, kind string, identity *string) (string, error) {
	return p.q.QuotaBaseForHost(ctx, host, kind, identity)
}

func (p *PortQuotaOps) SeedLimitHit(ctx context.Context, host ports.HostID, base, until, message string, bucket *string) (bool, error) {
	return p.q.SeedLimitHit(ctx, host, base, until, message, bucket)
}

func (p *PortQuotaOps) RunningModel(ctx context.Context, botID ports.BotID) (*string, error) {
	return p.q.RunningModel(ctx, botID)
}

func (p *PortQuotaOps) LimitClearedSince(ctx context.Context, botID ports.BotID, since time.Time) (bool, error) {
	return p.q.LimitClearedSince(ctx, botID, since)
}

func (p *PortQuotaOps) QuotaSnapshot(ctx context.Context) (map[ports.QuotaKey]ports.QuotaSnapshot, error) {
	if p.q.src.QuotaSnapshot == nil {
		return nil, unwired("typed quota snapshot of every key")
	}
	return p.q.src.QuotaSnapshot(ctx)
}

func (p *PortQuotaOps) QuotaReading(ctx context.Context, key ports.QuotaKey) (*ports.QuotaSnapshot, error) {
	q, err := p.q.QuotaReading(ctx, key)
	if err != nil || q == nil {
		return nil, err
	}
	return portQuota(*q), nil
}

func (p *PortQuotaOps) QuotaRecentlyHeld(botID ports.BotID) bool { return p.q.QuotaRecentlyHeld(botID) }

func portWindow(w *qm.Window) *ports.Window {
	if w == nil {
		return nil
	}
	return &ports.Window{UsedPct: w.UsedPct, ResetsAt: w.ResetsAt, ObservedAt: w.ObservedAt}
}

func portQuota(q qm.Quota) *ports.QuotaSnapshot {
	out := &ports.QuotaSnapshot{
		FiveHour: portWindow(q.FiveHour), SevenDay: portWindow(q.SevenDay), Fable: portWindow(q.Fable),
		ArgonWeekly: portWindow(q.ArgonWeekly), ClaudeGPTFiveHour: portWindow(q.ClaudeGPTFiveHour), ClaudeGPTWeekly: portWindow(q.ClaudeGPTWeekly),
		LimitHit: portLimitHit(q.LimitHit), Plan: q.Plan, UpdatedAt: q.UpdatedAt, Source: q.Source, Account: q.Account, Host: q.Host,
	}
	if rc := q.ResetCredits; rc != nil {
		credits := make([]ports.ResetCredit, len(rc.Credits))
		for i, c := range rc.Credits {
			credits[i] = ports.ResetCredit{ID: c.ID, Title: c.Title, Status: c.Status, GrantedAt: c.GrantedAt, ExpiresAt: c.ExpiresAt}
		}
		out.ResetCredits = &ports.ResetCredits{Available: rc.Available, Title: rc.Title, ExpiresAt: rc.ExpiresAt, Credits: credits}
	}
	return out
}

type Judge struct{ src Sources }

func NewJudge(src Sources) *Judge { return &Judge{src: src} }

var _ ports.JudgeOps = (*Judge)(nil)

func (j *Judge) PortMode() ports.Mode { return j.src.mode() }

func (j *Judge) ShadowSettled(ctx context.Context, assignmentID string, botID ports.BotID, turnID *ports.TurnID, turnStatus string, result *string) error {
	h, err := j.src.judge()
	if err != nil {
		return err
	}
	h.ScheduleReport(ctx, judge.ReportSettled{AssignmentID: assignmentID, BotID: botID, TurnID: turnID, TurnStatus: turnStatus, Result: result})
	return nil
}

func (j *Judge) StuckSweep(ctx context.Context) error {
	h, err := j.src.judge()
	if err != nil {
		return err
	}
	return h.StuckSweep(ctx)
}

func (j *Judge) ScheduleAssignment(ctx context.Context, assignmentID string) error {
	h, err := j.src.judge()
	if err != nil {
		return err
	}
	h.ScheduleAssignment(ctx, assignmentID)
	return nil
}

type HostProbes struct{ src Sources }

func NewHostProbes(src Sources) *HostProbes { return &HostProbes{src: src} }

var _ ports.HostProbes = (*HostProbes)(nil)

func (h *HostProbes) PortMode() ports.Mode { return h.src.mode() }

func (h *HostProbes) PaneShowsLoginProblem(ctx context.Context, runID ports.RunID) (*bool, error) {
	if h.src.Login != nil {
		if p := h.src.Login(); p != nil {
			return p.PaneShowsLoginProblem(ctx, runID)
		}
	}
	return nil, unwired("login probe")
}

func (h *HostProbes) ProcessDump(ctx context.Context, host ports.HostID) (string, error) {
	if h.src.Processes != nil {
		if p := h.src.Processes(); p != nil {
			return p.Dump(ctx, host)
		}
	}
	return "", unwired("process dump")
}

func (h *HostProbes) IdentityForHost(ctx context.Context, host ports.HostID, name string) (*ports.IdentityInfo, error) {
	if h.src.HostIDs != nil {
		if p := h.src.HostIDs(); p != nil {
			return p.IdentityForHost(ctx, host, name)
		}
	}
	return nil, unwired("host identities")
}

func (h *HostProbes) DeployBehind(ctx context.Context) (ports.DeployBehindInfo, error) {
	if h.src.DeployBehind != nil {
		return h.src.DeployBehind(ctx)
	}
	return ports.DeployBehindInfo{}, notPorted("deploy_now::behind")
}

func (h *HostProbes) ReleaseTriageHealthProbe(ctx context.Context) (json.RawMessage, bool, error) {
	if h.src.ReleaseTriageHealthProbe != nil {
		return h.src.ReleaseTriageHealthProbe(ctx)
	}
	return nil, false, notPorted("release_triage::issue::health_probe")
}

func (h *HostProbes) DueActionsSnapshot(ctx context.Context) (json.RawMessage, error) {
	if h.src.DueActionsSnapshot != nil {
		return h.src.DueActionsSnapshot(ctx)
	}
	return nil, notPorted("due_actions::snapshot")
}

func (h *HostProbes) PrimaryKeepWarmTick(context.Context) error {
	return notPorted("runners::primary_keep_warm::tick (the keep-warm loop drives keepwarm.Runner)")
}

func (h *HostProbes) IsShareBot(ctx context.Context, botID ports.BotID) (bool, error) {
	if h.src.Store == nil {
		return false, unwired("store")
	}
	var share bool
	err := h.src.Store.Read(func(q db.CoreConn) error {
		var err error
		share, err = db.IsShareBot(ctx, q, botID)
		return err
	})
	return share, err
}

type LocalAccount struct{ src Sources }

func NewLocalAccount(src Sources) *LocalAccount { return &LocalAccount{src: src} }

var _ ports.LocalAccountView = (*LocalAccount)(nil)

func (l *LocalAccount) PortMode() ports.Mode { return l.src.mode() }

func (l *LocalAccount) counts() BackgroundCounts {
	if l.src.Background == nil {
		return nil
	}
	return l.src.Background()
}

func (l *LocalAccount) BackgroundJobsKnown(runID ports.RunID) (uint32, bool) {
	c := l.counts()
	if c == nil {
		return 0, false
	}
	return c.Known(runID)
}

func (l *LocalAccount) BackgroundJobsDuration(runID ports.RunID) (ports.BackgroundJobsDuration, bool) {
	c := l.counts()
	if c == nil {
		return ports.BackgroundJobsDuration{}, false
	}
	d, ok := c.Duration(runID)
	if !ok {
		return ports.BackgroundJobsDuration{}, false
	}
	return ports.BackgroundJobsDuration{OldestUnixSecs: d.Since, ElapsedSecs: d.Secs, HasRunning: d.Stuck}, true
}

func (l *LocalAccount) DeployUserEscalated(approvalID string) bool {
	return l.src.DeployUserEscalated != nil && l.src.DeployUserEscalated(approvalID)
}

func (l *LocalAccount) DeployUserInterruptCall(approvalID string) bool {
	return l.src.DeployUserInterruptCall != nil && l.src.DeployUserInterruptCall(approvalID)
}

type IncidentState struct {
	mode     ports.Mode
	classify atomic.Uint32
	mu       sync.Mutex
	spool    map[string]ports.SpoolFoldStuck
	shims    map[string]string
}

func NewIncidentState(mode ports.Mode) *IncidentState {
	return &IncidentState{mode: mode, spool: map[string]ports.SpoolFoldStuck{}, shims: map[string]string{}}
}

var _ ports.IncidentState = (*IncidentState)(nil)

func (s *IncidentState) PortMode() ports.Mode { return s.mode }

func (s *IncidentState) ClassifyFailureCount() uint32 { return s.classify.Load() }

func (s *IncidentState) IncClassifyFailure() uint32 { return s.classify.Add(1) }

func (s *IncidentState) ResetClassifyFailure() { s.classify.Store(0) }

func (s *IncidentState) SpoolFoldStuckSnapshot() map[string]ports.SpoolFoldStuck {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]ports.SpoolFoldStuck, len(s.spool))
	for k, v := range s.spool {
		out[k] = v
	}
	return out
}

func (s *IncidentState) RemoteShimStaleSnapshot() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.shims))
	for k, v := range s.shims {
		out[k] = v
	}
	return out
}

func (s *IncidentState) SetSpoolFoldStuck(host string, v *ports.SpoolFoldStuck) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v == nil {
		delete(s.spool, host)
		return
	}
	s.spool[host] = *v
}

func (s *IncidentState) SetRemoteShimStale(host string, why *string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if why == nil {
		delete(s.shims, host)
		return
	}
	s.shims[host] = *why
}

type Window struct {
	maint.WindowPort
	mode ports.Mode
}

func NewWindow(store *db.CoreStore, mode ports.Mode) Window {
	return Window{WindowPort: maint.WindowPort{Store: store}, mode: mode}
}

var _ ports.MaintenancePort = Window{}

func (w Window) PortMode() ports.Mode { return w.mode }
