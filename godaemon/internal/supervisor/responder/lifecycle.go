package responder

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	watchdogLane       = "responder"
	bootstrapRequestID = "agm-responder-bootstrap-v1"
	bootstrapPrompt    = "這是 AGM 協調者的啟動握手，不是新的工作委派。\n\n請依恢復流程讀 handoff.md、`bin/agm inbox --role responder`、`bin/agm assignments --awaiting-review`，再用 `bin/agm state` 查即時狀態。你只負責回應 bot 的申請、交辦回報、核准請求與任務事件；使用者入口與系統巡檢是巡檢 AGM 的工作。\n\n請用一行繁體中文回覆「AGM 協調者已就緒」，不要自行建立工作。"
)

func notConfigured() error {
	return ports.NewLcConflict("responder is not set up", map[string]any{"reason": "responder_not_configured"})
}

func ResponderBot(ctx context.Context, s *db.CoreStore) (*db.Bot, error) {
	row, err := store.GetRole(ctx, s, store.RoleResponder)
	if err != nil || row.BotID == nil {
		return nil, err
	}
	var bot *db.Bot
	err = s.Read(func(q db.CoreConn) error {
		b, err := db.Fetch[db.Bot](ctx, q, *row.BotID)
		if err == nil && b != nil && b.DeletedAt == nil {
			bot = b
		}
		return err
	})
	return bot, err
}

func Liveness(ctx context.Context, s *db.CoreStore, botID string) (string, error) {
	out := "stopped"
	err := s.Read(func(q db.CoreConn) error {
		run, err := db.ActiveRun(ctx, q, botID)
		if err != nil || run == nil {
			return err
		}
		switch {
		case run.State == "starting":
			out = "starting"
		case run.State != "running":
		case run.AgentStatus == "working" || run.AgentStatus == "blocked":
			out = "busy"
		default:
			t, err := db.InFlightTurn(ctx, q, run.ID)
			if err != nil {
				return err
			}
			out = "idle"
			if t != nil {
				out = "busy"
			}
		}
		return nil
	})
	if err != nil {
		return "", &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
	}
	return out, nil
}

func activeRun(ctx context.Context, s *db.CoreStore, botID string) (*db.Run, error) {
	var run *db.Run
	err := s.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	return run, err
}

func upstream(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func (d Deps) lifecycleWired() bool {
	return !unwired(d.Store, d.Emit, d.Lifecycle)
}

func StartRequested(ctx context.Context, d Deps) error {
	if !d.lifecycleWired() {
		return ErrUnwired
	}
	bot, err := ResponderBot(ctx, d.Store)
	if err != nil {
		return upstream(err)
	}
	if bot == nil {
		return notConfigured()
	}
	if err := store.SetRoleDesiredRunning(ctx, d.Store, store.RoleResponder, true); err != nil {
		return &ports.LcError{Kind: ports.LcUpstream, Message: "could not persist desired_running (nothing was started): " + err.Error(), Cause: err}
	}
	return Start(ctx, d, nil)
}

func Start(ctx context.Context, d Deps, detail *string) error {
	if !d.lifecycleWired() {
		return ErrUnwired
	}
	bot, err := ResponderBot(ctx, d.Store)
	if err != nil {
		return upstream(err)
	}
	if bot == nil {
		return notConfigured()
	}
	run, err := activeRun(ctx, d.Store, bot.ID)
	if err != nil {
		return upstream(err)
	}
	switch {
	case run == nil:
		sctx, cancel := context.WithTimeout(ctx, d.startTimeout())
		err := d.Lifecycle.StartBot(sctx, bot.ID)
		cancel()
		if err != nil {
			return err
		}
	case run.State == "stopping":
		return ports.NewLcConflict("run_stopping", map[string]any{
			"run_id": run.ID, "retryable": true, "message": "上一個 run 還在停止中，等它收掉再啟動",
		})
	}
	pctx, pcancel := context.WithTimeout(ctx, d.startTimeout())
	err = d.Lifecycle.PromptControlPlane(pctx, bot.ID, bootstrapPrompt, bootstrapRequestID, DaemonSender)
	pcancel()
	if err != nil {
		slog.Warn("AGM responder bootstrap prompt was not delivered", "error", err)
	}
	_ = store.SetRoleStatusDetail(ctx, d.Store, store.RoleResponder, detail)
	sup, err := store.GetOrInit(ctx, d.Store)
	if err != nil {
		return upstream(err)
	}
	if sup.BotID != nil {
		d.Lifecycle.SpawnController(sup.Generation)
	}
	d.Emit("supervisor_changed", map[string]any{"responder": "started"})
	return nil
}

func Stop(ctx context.Context, d Deps) error {
	if !d.lifecycleWired() {
		return ErrUnwired
	}
	bot, err := ResponderBot(ctx, d.Store)
	if err != nil {
		return upstream(err)
	}
	if bot == nil {
		return notConfigured()
	}
	if err := store.SetRoleDesiredRunning(ctx, d.Store, store.RoleResponder, false); err != nil {
		return &ports.LcError{Kind: ports.LcUpstream, Message: "could not persist desired_running (nothing was stopped): " + err.Error(), Cause: err}
	}
	sctx, cancel := context.WithTimeout(ctx, d.stopTimeout())
	err = d.Lifecycle.StopBot(sctx, bot.ID)
	cancel()
	if err != nil {
		return err
	}
	d.Emit("supervisor_changed", map[string]any{"responder": "stopped"})
	return nil
}

func watched(row *store.RoleRow, quotaUnknownRetry bool) health.Watched {
	return health.Watched{
		Configured:   true,
		Wanted:       row.DesiredRunning != 0,
		WaitingQuota: row.Status == "waiting_quota" && !quotaUnknownRetry,
		Attempts:     row.WatchdogAttempts,
		NextAt:       row.WatchdogNextAt,
	}
}

func (d Deps) runtime() health.WatchdogRuntime {
	return health.WatchdogRuntime{
		Clock:     d.Clock,
		Deadlines: d.Deadlines,
		Emit:      d.Emit,
		Lock:      d.Lock,
		Push: func(ctx context.Context, key, kind string, payload map[string]any) (bool, error) {
			_, inserted, err := supervisorinbox.PushInbox(ctx, d.Store, key, kind, nil, nil, nil, payload)
			return inserted, err
		},
	}
}

func (d Deps) remember(ctx context.Context, attempts int64, wait int64, lastError *string) {
	at := health.IsoIn(d.Clock, wait)
	if store.SetRoleWatchdog(ctx, d.Store, store.RoleResponder, attempts, &at, lastError) == nil {
		d.Deadlines.Remember(d.Clock, watchdogLane, at, time.Duration(wait)*time.Second)
	}
}

func WatchdogTick(ctx context.Context, d Deps) error {
	if !d.lifecycleWired() || unwired(d.Clock, d.Deadlines, d.Lock, d.Quota) {
		return ErrUnwired
	}
	row, err := store.GetRole(ctx, d.Store, store.RoleResponder)
	if err != nil {
		return nil
	}
	bot, err := ResponderBot(ctx, d.Store)
	if err != nil {
		return nil
	}
	if bot == nil {
		if row.BotID != nil {
			reportMissing(ctx, d.Store, *row.BotID)
		}
		return nil
	}
	liveness, err := Liveness(ctx, d.Store, bot.ID)
	if err != nil {
		return nil
	}
	retryDue := row.NotifyNextAt == nil || Past(*row.NotifyNextAt)
	quotaUnknownRetry := retryDue && QuotaStateOf(ctx, d.Store, d.Quota, *bot).Kind == QuotaUnknown
	isPast := func(at string) bool { return d.Deadlines.Past(d.Clock, watchdogLane, at) }
	switch health.PlanFor(watched(row, quotaUnknownRetry), liveness, isPast) {
	case health.PlanIdle:
		if (liveness == "idle" || liveness == "busy") && (row.WatchdogAttempts > 0 || row.WatchdogNextAt != nil) {
			_ = store.SetRoleWatchdog(ctx, d.Store, store.RoleResponder, 0, nil, nil)
			d.Deadlines.Clear(watchdogLane)
		}
	case health.PlanWaitSchedule:
		d.remember(ctx, row.WatchdogAttempts, health.BackoffSecs(row.WatchdogAttempts), nil)
	case health.PlanWait:
	case health.PlanGaveUp:
		why := fmt.Sprintf("協調者自動啟動 %d 次後仍未持續存活", health.MaxAttempts)
		if row.WatchdogLastError != nil {
			why = *row.WatchdogLastError
		}
		health.ReportGaveUp(ctx, d.Store, d.runtime(), health.GaveUpResponder, why)
	case health.PlanStart:
		d.watchdogStart(ctx, bot.ID, quotaUnknownRetry, isPast)
	}
	return nil
}

func (d Deps) watchdogStart(ctx context.Context, botID string, quotaUnknownRetry bool, isPast func(string) bool) {
	unlock, err := d.Lock.Lock(ctx)
	if err != nil {
		return
	}
	defer unlock()
	row, err := store.GetRole(ctx, d.Store, store.RoleResponder)
	if err != nil {
		return
	}
	liveness, err := Liveness(ctx, d.Store, botID)
	if err != nil {
		return
	}
	if health.PlanFor(watched(row, quotaUnknownRetry), liveness, isPast) != health.PlanStart {
		slog.Info("協調者看門狗放掉這一次自動啟動：拿到鎖時狀態已經變了", "liveness", liveness, "wanted", row.DesiredRunning)
		return
	}
	attempt := row.WatchdogAttempts + 1
	detail := fmt.Sprintf("watchdog 自動重新啟動（第 %d 次）", attempt)
	err = Start(ctx, d, &detail)
	if err == nil {
		d.remember(ctx, attempt, health.BackoffSecs(attempt), nil)
		return
	}
	why := fmt.Sprintf("%v", err)
	if attempt < health.MaxAttempts {
		d.remember(ctx, attempt, health.BackoffSecs(attempt), &why)
		return
	}
	if store.SetRoleWatchdog(ctx, d.Store, store.RoleResponder, attempt, nil, &why) == nil {
		d.Deadlines.Clear(watchdogLane)
	}
	health.ReportGaveUp(ctx, d.Store, d.runtime(), health.GaveUpResponder, why)
}

func reportMissing(ctx context.Context, s *db.CoreStore, botID string) {
	detail := "登記的協調者 bot 不存在（已刪除）；事件留在它的 inbox，請重新 `agm responder setup` 與 start"
	_ = store.SetRoleStatusDetail(ctx, s, store.RoleResponder, &detail)
	now := db.Now()
	hour := now
	if len(hour) > 13 {
		hour = hour[:13]
	}
	_, inserted, err := supervisorinbox.PushInbox(ctx, s, "responder_bot_missing:"+botID+":"+hour, "responder_bot_missing", nil, nil, nil, map[string]any{
		"bot_id": botID,
		"action": "`bin/agm responder setup` 再 `responder start`；bot 申請留在協調者佇列，等超過 5 分鐘的核准會改派給巡檢",
	})
	if err == nil && inserted {
		slog.Error("the configured AGM responder bot is gone; its events stay queued", "bot_id", botID)
	}
}

func strictBotHost(ctx context.Context, s *db.CoreStore, botID string) *string {
	var host *string
	_ = s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT p.host FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?", botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var h *string
			if rows.Scan(db.StrictDests(&h)...) == nil && h != nil && strings.TrimSpace(*h) != "" {
				host = h
			}
		}
		return rows.Err()
	})
	return host
}
