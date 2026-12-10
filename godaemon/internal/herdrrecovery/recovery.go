package herdrrecovery

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	LocalHost     = "local"
	AttemptWindow = 30 * time.Minute
	MaxAttempts   = 3

	KindRecoveryDone      = "herdr_recovery_done"
	KindSupervisorChanged = "supervisor_changed"

	alertReason  = "herdr_unexpected_restart"
	alertSubject = "local herdr"
	alertAction  = "請檢查 herdr 與 bot 狀態；遺失的 child pane 不會由 daemon 重建。"
	alertKeyHead = "ops_alert:daemon:herdr_unexpected_restart:"
	detailFormat = "herdr 本機非預期重啟：頂層 bot 接回 %d 顆（%s），失敗 %d 顆（%s），遺失 child pane %d 個（%s）。%s%s"
	limitedNote  = "已達自動接回上限。"
	skippedNote  = "接回略過：%s。"
	failedFormat = "%s（%s）"
	noneLabel    = "無"
	nameJoiner   = "、"

	SkipMaintenanceStarted = "maintenance_started_during_backoff"
	SkipNoTopLevelRuns     = "no_top_level_runs_remain"
	SkipPanesStillHosted   = "active_run_panes_still_host_agents"
	SkipFenceStale         = "host_fence_stale"
	skipRunsUnavailable    = "active_runs_unavailable:"
	skipPaneListFailed     = "pane_list_failed:"
)

var Backoff = [MaxAttempts]time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second}

type Guard struct {
	attempts []ports.MonoTime
}

func (g *Guard) delay(now ports.MonoTime) (time.Duration, bool) {
	for len(g.attempts) > 0 && time.Duration(now-g.attempts[0]) >= AttemptWindow {
		g.attempts = g.attempts[1:]
	}
	if len(g.attempts) >= MaxAttempts {
		return 0, false
	}
	return Backoff[len(g.attempts)], true
}

func (g *Guard) record(now ports.MonoTime) {
	g.attempts = append(g.attempts, now)
}

type Resumed struct {
	BotID string
	Name  string
	RunID string
}

type Failed struct {
	BotID string
	Name  string
	Error string
}

type Report struct {
	RecoveryID   string
	Resumed      []Resumed
	Failed       []Failed
	ChildrenLost []LostChild
	Limited      bool
	Skipped      *string
}

func (r Report) JSON() map[string]any {
	resumed := make([]any, 0, len(r.Resumed))
	for _, b := range r.Resumed {
		resumed = append(resumed, map[string]any{"bot_id": b.BotID, "name": b.Name, "run_id": b.RunID})
	}
	failed := make([]any, 0, len(r.Failed))
	for _, b := range r.Failed {
		failed = append(failed, map[string]any{"bot_id": b.BotID, "name": b.Name, "error": b.Error})
	}
	children := make([]any, 0, len(r.ChildrenLost))
	for _, c := range r.ChildrenLost {
		children = append(children, map[string]any{"bot_id": c.BotID, "name": c.Name, "parent_bot_id": optional(c.ParentBotID)})
	}
	return map[string]any{
		"recovery_id":   r.RecoveryID,
		"resumed":       resumed,
		"failed":        failed,
		"children_lost": children,
		"limited":       r.Limited,
		"skipped":       optional(r.Skipped),
	}
}

type Maintenance interface {
	HerdrUpgradeRunning(host string) bool
	HerdrMaintenanceActive(ctx context.Context) (bool, error)
}

type PassLock interface {
	LockHostPass(ctx context.Context, host string) (held context.Context, unlock func(), err error)
}

type Restarter interface {
	RestartBotResumeNative(ctx context.Context, botID ports.BotID) (ports.RunID, error)
}

type Emitter interface {
	Emit(ctx context.Context, kind string, payload any) error
}

type Deps struct {
	Store       *db.CoreStore
	Herdr       ports.HerdrPort
	Authority   ports.HostAuthority
	Maintenance Maintenance
	PassLock    PassLock
	Restarter   Restarter
	Clock       ports.Clock
	Events      Emitter
}

type Service struct {
	d Deps
}

func New(d Deps) *Service {
	return &Service{d: d}
}

func (s *Service) Publish(ctx context.Context, report Report) {
	if err := s.d.Events.Emit(ctx, KindRecoveryDone, report.JSON()); err != nil {
		slog.Warn("herdr_recovery_done not emitted", "recovery_id", report.RecoveryID, "error", err)
	}
	key := alertKeyHead + report.RecoveryID
	payload := supervisorinbox.OpsAlertPayload(alertReason, alertSubject, map[string]any{
		"recovery_id":         report.RecoveryID,
		"resumed_count":       len(report.Resumed),
		"failed_count":        len(report.Failed),
		"children_lost_count": len(report.ChildrenLost),
		"limited":             report.Limited,
		"skipped":             optional(report.Skipped),
	}, Detail(report), alertAction)
	_, inserted, err := supervisorinbox.PushOpsAlert(ctx, s.d.Store, key, nil, payload)
	if err != nil {
		slog.Error("could not queue the herdr recovery ops_alert", "recovery_id", report.RecoveryID, "error", err)
		return
	}
	if !inserted {
		return
	}
	if err := s.d.Events.Emit(ctx, KindSupervisorChanged, map[string]any{"ops_alert": key}); err != nil {
		slog.Warn("supervisor_changed not emitted", "recovery_id", report.RecoveryID, "error", err)
	}
}

func Detail(report Report) string {
	resumed := make([]string, 0, len(report.Resumed))
	for _, b := range report.Resumed {
		resumed = append(resumed, b.Name)
	}
	failed := make([]string, 0, len(report.Failed))
	for _, b := range report.Failed {
		failed = append(failed, fmt.Sprintf(failedFormat, b.Name, b.Error))
	}
	children := make([]string, 0, len(report.ChildrenLost))
	for _, c := range report.ChildrenLost {
		children = append(children, c.Name)
	}
	limited, skipped := "", ""
	if report.Limited {
		limited = limitedNote
	}
	if report.Skipped != nil {
		skipped = fmt.Sprintf(skippedNote, *report.Skipped)
	}
	return fmt.Sprintf(detailFormat, len(resumed), describe(resumed), len(failed), describe(failed), len(children), describe(children), limited, skipped)
}

func describe(names []string) string {
	if len(names) == 0 {
		return noneLabel
	}
	return strings.Join(names, nameJoiner)
}

func (s *Service) Recover(ctx context.Context, fence ports.HostFence, session ports.SessionID, guard *Guard) *Report {
	if !s.fenceCurrent(ctx, fence) {
		return nil
	}
	if s.maintenanceOwnsReconnect(ctx) {
		slog.Info("herdr recovery skipped: a herdr update or maintenance window owns this reconnect")
		return nil
	}
	held, unlock, err := s.d.PassLock.LockHostPass(ctx, LocalHost)
	if err != nil {
		slog.Warn("herdr recovery could not take the host pass lock", "error", err)
		return nil
	}
	defer unlock()

	first, err := s.affected(ctx)
	if err != nil {
		slog.Warn("herdr recovery could not read active bot runs", "error", err)
		return nil
	}
	if len(first.Resume) == 0 && len(first.Children) == 0 {
		return nil
	}
	unoccupied, err := s.allRunPanesAreUnoccupied(ctx, fence, session, first)
	if err != nil {
		slog.Warn("herdr recovery could not inspect run panes after reconnect", "error", err)
		return nil
	}
	if !unoccupied {
		return nil
	}

	report := &Report{RecoveryID: db.NewULID(), ChildrenLost: first.Children}
	if len(first.Resume) == 0 {
		return report
	}

	delay, ok := guard.delay(s.d.Clock.MonoNow())
	if !ok {
		report.Limited = true
		slog.Error(fmt.Sprintf("herdr recovery circuit open: already attempted %d recoveries in 30 minutes", MaxAttempts))
		return report
	}
	if err := s.d.Clock.Sleep(ctx, delay); err != nil {
		return nil
	}

	if !s.fenceCurrent(ctx, fence) {
		report.Skipped = skip(SkipFenceStale)
		return report
	}
	if s.maintenanceOwnsReconnect(ctx) {
		report.Skipped = skip(SkipMaintenanceStarted)
		return report
	}
	plan, err := s.affected(ctx)
	if err != nil {
		report.Skipped = skip(skipRunsUnavailable + err.Error())
		return report
	}
	report.ChildrenLost = plan.Children
	if len(plan.Resume) == 0 {
		report.Skipped = skip(SkipNoTopLevelRuns)
		return report
	}
	unoccupied, err = s.allRunPanesAreUnoccupied(ctx, fence, session, plan)
	if err != nil {
		report.Skipped = skip(skipPaneListFailed + err.Error())
		return report
	}
	if !unoccupied {
		report.Skipped = skip(SkipPanesStillHosted)
		return report
	}

	guard.record(s.d.Clock.MonoNow())
	slog.Warn("herdr server restarted unexpectedly; reattaching top-level bots", "bots", len(plan.Resume), "children", len(report.ChildrenLost), "delay_secs", int64(delay/time.Second))
	for _, bot := range plan.Resume {
		if !s.fenceCurrent(ctx, fence) {
			report.Skipped = skip(SkipFenceStale)
			break
		}
		runID, err := s.d.Restarter.RestartBotResumeNative(held, bot.BotID)
		if err != nil {
			report.Failed = append(report.Failed, Failed{BotID: bot.BotID, Name: bot.Name, Error: err.Error()})
			continue
		}
		report.Resumed = append(report.Resumed, Resumed{BotID: bot.BotID, Name: bot.Name, RunID: runID})
	}
	return report
}

func (s *Service) affected(ctx context.Context) (Affected, error) {
	var plan Affected
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		plan, err = AffectedOn(ctx, q, LocalHost)
		return err
	})
	return plan, err
}

func (s *Service) allRunPanesAreUnoccupied(ctx context.Context, fence ports.HostFence, session ports.SessionID, plan Affected) (bool, error) {
	botIDs := map[string]struct{}{}
	for _, bot := range plan.Resume {
		botIDs[bot.BotID] = struct{}{}
	}
	for _, child := range plan.Children {
		botIDs[child.BotID] = struct{}{}
	}
	if len(botIDs) == 0 {
		return false, nil
	}
	var runs []db.Run
	if err := s.d.Store.Read(func(q db.CoreConn) error {
		all, err := db.AllActiveRuns(ctx, q)
		for _, run := range all {
			if _, ok := botIDs[run.BotID]; ok {
				runs = append(runs, run)
			}
		}
		return err
	}); err != nil {
		return false, err
	}
	if len(runs) != len(botIDs) {
		return false, nil
	}
	for _, run := range runs {
		if run.PaneID == nil || *run.PaneID == "" {
			return false, nil
		}
	}
	panes, err := s.d.Herdr.PaneList(ctx, fence, session, "")
	if err != nil {
		return false, err
	}
	for _, run := range runs {
		for _, pane := range panes {
			if pane.ID == *run.PaneID {
				if pane.Agent != nil {
					return false, nil
				}
				break
			}
		}
	}
	return true, nil
}

func (s *Service) fenceCurrent(ctx context.Context, fence ports.HostFence) bool {
	current, err := s.d.Authority.IsCurrent(ctx, fence)
	if err != nil {
		slog.Warn("herdr recovery stopped: could not check the host fence", "error", err)
		return false
	}
	if !current {
		slog.Info("herdr recovery stopped: the host fence is no longer current", "generation", fence.Generation)
	}
	return current
}

func (s *Service) maintenanceOwnsReconnect(ctx context.Context) bool {
	if s.d.Maintenance.HerdrUpgradeRunning(LocalHost) {
		return true
	}
	active, err := s.d.Maintenance.HerdrMaintenanceActive(ctx)
	if err != nil {
		slog.Warn("herdr recovery skipped: could not read maintenance state", "error", err)
		return true
	}
	return active
}

func skip(reason string) *string {
	return &reason
}

func optional(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}
