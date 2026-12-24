package health

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const patrolLane = "patrol"

type WatchdogRuntime struct {
	Clock        ports.Clock
	Deadlines    *DeadlineCache
	Liveness     func(ctx context.Context, botID string) (string, error)
	StartManager func(ctx context.Context, detail string) error
	Emit         func(event string, payload map[string]any)
	Push         func(ctx context.Context, eventKey, kind string, payload map[string]any) (bool, error)
	Lock         OpMutex
}

type OpMutex interface {
	Lock(ctx context.Context) (func(), error)
}

type GaveUpWho int

const (
	GaveUpManager GaveUpWho = iota
	GaveUpResponder
)

func (rt WatchdogRuntime) nowPast(at string) bool {
	return rt.Deadlines.Past(rt.Clock, patrolLane, at)
}

func WatchdogTick(ctx context.Context, s *db.CoreStore, rt WatchdogRuntime) {
	sup, err := store.GetOrInit(ctx, s)
	if err != nil || sup.BotID == nil {
		return
	}
	botID := *sup.BotID
	liveness, err := rt.Liveness(ctx, botID)
	if err != nil {
		slog.Warn("supervisor watchdog cannot read manager liveness; skipping this tick", "error", err)
		return
	}
	switch PlanManager(*sup, liveness, rt.nowPast) {
	case PlanIdle:
		if (liveness == "idle" || liveness == "busy") && (sup.WatchdogAttempts > 0 || sup.WatchdogNextAt != nil) {
			_ = store.SetWatchdog(ctx, s, 0, nil)
			rt.Deadlines.Clear(patrolLane)
		}
	case PlanWaitSchedule:
		rt.scheduleNext(ctx, s, sup.WatchdogAttempts)
	case PlanWait:
	case PlanGaveUp:
		why := fmt.Sprintf("自動啟動 %d 次後仍未持續存活（最後一次啟動有回 Ok，但 CLI 隨即結束）", MaxAttempts)
		if sup.WatchdogLastError != nil {
			why = *sup.WatchdogLastError
		}
		ReportGaveUp(ctx, s, rt, GaveUpManager, why)
	case PlanStart:
		rt.start(ctx, s, botID, sup.WatchdogAttempts)
	}
}

func (rt WatchdogRuntime) scheduleNext(ctx context.Context, s *db.CoreStore, attempts int64) {
	wait := BackoffSecs(attempts)
	at := IsoIn(rt.Clock, wait)
	slog.Info("supervisor is down and wanted; scheduling an automatic start", "attempts", attempts, "wait", wait)
	if store.SetWatchdog(ctx, s, attempts, &at) == nil {
		rt.Deadlines.Remember(rt.Clock, patrolLane, at, time.Duration(wait)*time.Second)
	}
}

func (rt WatchdogRuntime) start(ctx context.Context, s *db.CoreStore, botID string, failures int64) {
	unlock, err := rt.Lock.Lock(ctx)
	if err != nil {
		return
	}
	defer unlock()
	sup, err := store.GetOrInit(ctx, s)
	if err != nil {
		return
	}
	liveness, err := rt.Liveness(ctx, botID)
	if err != nil {
		return
	}
	if PlanManager(*sup, liveness, rt.nowPast) != PlanStart {
		return
	}
	attempt := failures + 1
	detail := fmt.Sprintf("watchdog 自動重新啟動（第 %d 次）", attempt)
	err = rt.StartManager(ctx, detail)
	if err == nil {
		slog.Info("supervisor watchdog started the manager", "attempt", attempt)
		rt.scheduleNext(ctx, s, attempt)
		return
	}
	why := err.Error()
	slog.Warn("supervisor watchdog failed to start the manager", "attempt", attempt, "error", why)
	if attempt >= MaxAttempts {
		_ = store.SetWatchdog(ctx, s, attempt, nil)
		rt.Deadlines.Clear(patrolLane)
		ReportGaveUp(ctx, s, rt, GaveUpManager, why)
		return
	}
	rt.scheduleNext(ctx, s, attempt)
	msg := fmt.Sprintf("watchdog 自動啟動失敗（第 %d 次）：%s", attempt, why)
	_ = store.SetStatusDetail(ctx, s, &msg)
}

func ReportGaveUp(ctx context.Context, s *db.CoreStore, rt WatchdogRuntime, who GaveUpWho, why string) {
	var at *string
	switch who {
	case GaveUpManager:
		_, _ = store.MarkWatchdogGaveUp(ctx, s, why)
		sup, err := store.GetOrInit(ctx, s)
		if err != nil {
			return
		}
		at = sup.WatchdogGaveUpAt
	case GaveUpResponder:
		_, _ = store.MarkRoleWatchdogGaveUp(ctx, s, store.RoleResponder, why)
		r, err := store.GetRole(ctx, s, store.RoleResponder)
		if err != nil {
			return
		}
		at = r.WatchdogGaveUpAt
	}
	if at == nil {
		return
	}
	var key, kind string
	var payload map[string]any
	switch who {
	case GaveUpManager:
		key = "watchdog:gave_up:" + *at
		kind = "watchdog_gave_up"
		payload = map[string]any{
			"attempts":   MaxAttempts,
			"why":        why,
			"gave_up_at": *at,
			"action":     "手動 `bin/agm supervisor-start`；自動重試不會再發生，直到有人重新啟動它",
		}
	case GaveUpResponder:
		key = "responder_watchdog:gave_up:" + *at
		kind = "responder_watchdog_gave_up"
		payload = map[string]any{
			"why":        why,
			"gave_up_at": *at,
			"action":     "`bin/agm responder-start`；bot 申請留在 inbox，等超過 5 分鐘的核准會改派給巡檢裁示",
		}
	}
	inserted, err := rt.Push(ctx, key, kind, payload)
	if err != nil || !inserted {
		return
	}
	switch who {
	case GaveUpManager:
		slog.Error("supervisor watchdog gave up; the manager stays down", "attempts", MaxAttempts, "why", why)
		msg := fmt.Sprintf("watchdog 連續 %d 次自動啟動後仍沒有活著，已停止重試；請手動 supervisor-start。原因：%s", MaxAttempts, why)
		_ = store.SetStatusDetail(ctx, s, &msg)
		rt.Emit("supervisor_changed", map[string]any{"watchdog": "gave_up", "why": why})
	case GaveUpResponder:
		slog.Error("AGM responder watchdog gave up", "why", why)
		msg := "watchdog 已停止重試；請手動 responder-start。原因：" + why
		_ = store.SetRoleStatusDetail(ctx, s, store.RoleResponder, &msg)
		rt.Emit("supervisor_changed", map[string]any{"responder": "watchdog_gave_up"})
	}
}
