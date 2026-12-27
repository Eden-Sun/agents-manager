package schedules

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agycopy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	ReadyTimeout       = 120 * time.Second
	baseReadyPoll      = 500 * time.Millisecond
	agySQLite3Missing  = agycopy.SQLite3Missing
	localHost          = "local"
	baseLockedBySystem = "schedule"
)

type BaseLifecycle interface {
	StartBotWith(ctx context.Context, bot ports.BotID, opts ports.StartOpts) (ports.RunID, error)
	RestartBotWith(ctx context.Context, bot ports.BotID, opts ports.StartOpts) (ports.RunID, error)
}

type BaseService struct {
	store           *db.CoreStore
	life            BaseLifecycle
	agy             AgyBase
	tracker         *BuildTracker
	runner          atomic.Pointer[Runner]
	mu              sync.Mutex
	locks           map[string]*sync.Mutex
	inFlight        map[string]struct{}
	poll            time.Duration
	timeout         time.Duration
	seedTimeout     time.Duration
	seedBindTimeout time.Duration
	wait            func(ctx context.Context, d time.Duration) bool
}

var _ BaseDispatcher = (*BaseService)(nil)

func NewBaseService(store *db.CoreStore, life BaseLifecycle, agy AgyBase) *BaseService {
	return &BaseService{
		store: store, life: life, agy: agy, tracker: NewBuildTracker(),
		locks: map[string]*sync.Mutex{}, inFlight: map[string]struct{}{},
		poll: baseReadyPoll, timeout: ReadyTimeout, wait: pollWait,
		seedTimeout: SeedTimeout, seedBindTimeout: seedBindTimeout,
	}
}

func (b *BaseService) Attach(r *Runner) { b.runner.Store(r) }

func (b *BaseService) Tracker() *BuildTracker { return b.tracker }

func (b *BaseService) fetchBot(ctx context.Context, botID string) (*db.Bot, error) {
	var bot *db.Bot
	err := b.store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, botID)
		return err
	})
	return bot, err
}

func (b *BaseService) loadBot(ctx context.Context, botID string) (*db.Bot, error) {
	bot, err := b.fetchBot(ctx, botID)
	if err != nil || bot == nil || bot.DeletedAt != nil {
		return nil, err
	}
	return bot, nil
}

func (b *BaseService) requireBot(ctx context.Context, botID string) (*db.Bot, *apierr.Error) {
	bot, err := b.loadBot(ctx, botID)
	if err != nil {
		return nil, dbErr(err)
	}
	if bot == nil {
		return nil, notFound("bot")
	}
	return bot, nil
}

func (b *BaseService) Status(ctx context.Context, botID string) (map[string]any, *apierr.Error) {
	if _, e := b.requireBot(ctx, botID); e != nil {
		return nil, e
	}
	return b.status(ctx, botID)
}

func (b *BaseService) status(ctx context.Context, botID string) (map[string]any, *apierr.Error) {
	var v map[string]any
	err := b.store.Read(func(q db.CoreConn) error {
		var err error
		v, err = BaseStatusJSON(ctx, q, b.tracker, botID)
		return err
	})
	if err != nil {
		return nil, dbErr(err)
	}
	return v, nil
}

func (b *BaseService) Lock(ctx context.Context, botID, by string) (map[string]any, *apierr.Error) {
	bot, e := b.requireBot(ctx, botID)
	if e != nil {
		return nil, e
	}
	s, e := b.lockLatest(ctx, bot, by)
	if e != nil {
		return nil, e
	}
	return SnapshotView(s), nil
}

func (b *BaseService) lockLatest(ctx context.Context, bot *db.Bot, by string) (*Snapshot, *apierr.Error) {
	if !SupportedBaseKind(bot.Kind) {
		return nil, UnsupportedBase(bot.ID)
	}
	var sid string
	var transcript *string
	var ok bool
	if err := b.store.Read(func(q db.CoreConn) (err error) {
		sid, transcript, ok, err = LatestSession(ctx, q, bot.ID)
		return err
	}); err != nil {
		return nil, dbErr(err)
	}
	if !ok {
		return nil, noSession(bot.ID)
	}
	copiedOn := ""
	if bot.Kind == "agy" {
		copied, host, release, e := b.copyAgy(ctx, bot, sid)
		if e != nil {
			return nil, e
		}
		defer release()
		sid, transcript, copiedOn = copied, nil, host
	}
	if transcript != nil && strings.TrimSpace(*transcript) == "" {
		transcript = nil
	}
	var out *Snapshot
	err := b.store.Write(ctx, func(q db.CoreConn) (err error) {
		if bot.Kind == "agy" {
			if err := agycopy.RecordCopy(ctx, q, sid, bot.ID, copiedOn, bot.Identity, "base", nil); err != nil {
				return err
			}
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO bot_base_snapshots (bot_id, session_id, transcript_path, locked_at, locked_by) VALUES (?,?,?,?,?)
         ON CONFLICT(bot_id) DO UPDATE SET session_id = excluded.session_id, transcript_path = excluded.transcript_path, locked_at = excluded.locked_at, locked_by = excluded.locked_by`,
			bot.ID, sid, transcript, db.Now(), by); err != nil {
			return err
		}
		out, err = GetSnapshot(ctx, q, bot.ID)
		return err
	})
	if err != nil {
		return nil, dbErr(err)
	}
	if bot.Kind == "agy" {
		b.spawnSweep(bot.ID)
	}
	if out == nil {
		return nil, dbErr(errors.New("snapshot vanished"))
	}
	return out, nil
}

func (b *BaseService) Clear(ctx context.Context, botID string) (map[string]any, *apierr.Error) {
	if _, e := b.requireBot(ctx, botID); e != nil {
		return nil, e
	}
	if err := b.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "DELETE FROM bot_base_snapshots WHERE bot_id = ?", botID)
		return err
	}); err != nil {
		return nil, dbErr(err)
	}
	b.spawnSweep(botID)
	return map[string]any{"locked": false}, nil
}

func (b *BaseService) Build(ctx context.Context, botID string) (map[string]any, *apierr.Error) {
	bot, e := b.requireBot(ctx, botID)
	if e != nil {
		return nil, e
	}
	if !SupportedBaseKind(bot.Kind) {
		return nil, UnsupportedBase(bot.ID)
	}
	b.SpawnEnsure(bot.ID, bot.ProjectID)
	return b.status(ctx, bot.ID)
}

func (b *BaseService) host() Host {
	if r := b.runner.Load(); r != nil {
		return r.host
	}
	return nil
}

func (b *BaseService) emit(ctx context.Context, kind string, payload map[string]any) {
	if h := b.host(); h != nil {
		h.Emit(ctx, kind, payload)
	}
}

func (b *BaseService) progress(ctx context.Context, botID, state string, message *string) {
	b.emit(ctx, "base_snapshot_progress", map[string]any{"bot_id": botID, "state": state, "message": strOrNil(message)})
}

func (b *BaseService) SpawnEnsure(botID, projectID string) {
	h := b.host()
	if h == nil {
		slog.Warn("base snapshot: runner not attached, build skipped", "bot", botID)
		return
	}
	b.tracker.Begin(botID)
	h.Spawn("schedules-base-ensure", func(ctx context.Context) {
		defer b.tracker.End(botID)
		if e := b.Ensure(ctx, botID, projectID); e != nil {
			slog.Warn("base snapshot: background build failed", "bot", botID, "error", e.Body)
		}
	})
}

func (b *BaseService) snapshot(ctx context.Context, botID string) (*Snapshot, error) {
	var s *Snapshot
	err := b.store.Read(func(q db.CoreConn) error {
		var err error
		s, err = GetSnapshot(ctx, q, botID)
		return err
	})
	return s, err
}

func (b *BaseService) Ensure(ctx context.Context, botID, projectID string) *apierr.Error {
	s, err := b.snapshot(ctx, botID)
	if err != nil {
		return dbErr(err)
	}
	if s != nil {
		return nil
	}
	made, e := b.ensureLocked(ctx, botID, projectID)
	if e != nil {
		b.tracker.Fail(botID, FailureMessage(e.Body, fmt.Sprintf("%v", e.Body)))
		return e
	}
	if made {
		b.tracker.Succeed(botID)
	}
	return nil
}

func (b *BaseService) lockFor(botID string) *sync.Mutex {
	b.mu.Lock()
	defer b.mu.Unlock()
	l, ok := b.locks[botID]
	if !ok {
		l = &sync.Mutex{}
		b.locks[botID] = l
	}
	return l
}

func (b *BaseService) ensureLocked(ctx context.Context, botID, projectID string) (bool, *apierr.Error) {
	l := b.lockFor(botID)
	l.Lock()
	defer l.Unlock()
	s, err := b.snapshot(ctx, botID)
	if err != nil {
		return false, dbErr(err)
	}
	if s != nil {
		return false, nil
	}
	made, e := b.ensureOnce(ctx, botID, projectID)
	switch {
	case e != nil:
		m := FailureMessage(e.Body, fmt.Sprintf("%v", e.Body))
		b.progress(ctx, botID, "failed", &m)
	case made:
		b.progress(ctx, botID, "ready", nil)
	}
	return made, e
}

func createFailed(botID, botName, why string) *apierr.Error {
	return conflict(map[string]any{"error": "conflict", "reason": "base_snapshot_create_failed", "bot_id": botID,
		"message": fmt.Sprintf("找不到 %s 的基準快照，自動製作也失敗：%s", botName, why)})
}

func (b *BaseService) ensureOnce(ctx context.Context, botID, projectID string) (bool, *apierr.Error) {
	var eligible bool
	if err := b.store.Read(func(q db.CoreConn) error {
		pid := projectID
		_, ok, err := EligibleBotTx(ctx, q, botID, &pid)
		eligible = ok
		return err
	}); err != nil {
		return false, dbErr(err)
	}
	if !eligible {
		return false, nil
	}
	bot, err := b.loadBot(ctx, botID)
	if err != nil {
		return false, dbErr(err)
	}
	if bot == nil {
		return false, nil
	}
	if !SupportedBaseKind(bot.Kind) {
		return false, UnsupportedBase(botID)
	}
	has, err := b.hasSession(ctx, botID)
	if err != nil {
		return false, dbErr(err)
	}
	if r := b.runner.Load(); !has && r != nil && r.window(ctx) != windowClear {
		return false, nil
	}
	b.progress(ctx, botID, "building", nil)
	if !has {
		active, err := b.activeRun(ctx, botID)
		if err != nil {
			return false, dbErr(err)
		}
		if active == nil {
			if _, err := b.life.StartBotWith(ctx, ports.BotID(botID), ports.StartOpts{}); err != nil {
				return false, createFailed(botID, bot.Name, fmt.Sprintf("啟動失敗（%v）", err))
			}
		}
		if bot.Kind == "agy" {
			if err := b.seedAgy(ctx, bot); err != nil {
				return false, createFailed(botID, bot.Name, err.Error())
			}
		}
		deadline := time.Now().Add(b.timeout)
		for {
			has, err := b.hasSession(ctx, botID)
			if err != nil {
				return false, dbErr(err)
			}
			if has {
				break
			}
			if !time.Now().Before(deadline) || !b.wait(ctx, b.poll) {
				return false, createFailed(botID, bot.Name, "等不到 bot 回報對話 session")
			}
		}
	}
	if _, e := b.lockLatest(ctx, bot, baseLockedBySystem); e != nil {
		return false, e
	}
	return true, nil
}

func (b *BaseService) hasSession(ctx context.Context, botID string) (bool, error) {
	var ok bool
	err := b.store.Read(func(q db.CoreConn) error {
		var err error
		_, _, ok, err = LatestSession(ctx, q, botID)
		return err
	})
	return ok, err
}

func (b *BaseService) activeRun(ctx context.Context, botID string) (*db.Run, error) {
	var run *db.Run
	err := b.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	return run, err
}

func (b *BaseService) botHost(ctx context.Context, botID string) (string, error) {
	var host string
	err := b.store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, botID)
		return err
	})
	return host, err
}

func (b *BaseService) Dispatch(ctx context.Context, occurrenceID string) {
	b.mu.Lock()
	if _, dup := b.inFlight[occurrenceID]; dup {
		b.mu.Unlock()
		return
	}
	b.inFlight[occurrenceID] = struct{}{}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.inFlight, occurrenceID)
		b.mu.Unlock()
	}()
	if _, err := b.DispatchOnce(ctx, occurrenceID); err != nil {
		slog.Warn("from-base dispatch failed; ledger keeps it pending", "occurrence", occurrenceID, "error", err)
	}
}

func (b *BaseService) DispatchOnce(ctx context.Context, occurrenceID string) (bool, error) {
	r := b.runner.Load()
	if r == nil {
		return false, errors.New("base dispatch: runner not attached")
	}
	var occ *Occurrence
	var sched *Schedule
	err := b.store.Read(func(q db.CoreConn) error {
		var err error
		if occ, err = GetOccurrence(ctx, q, occurrenceID); err != nil || occ == nil {
			return err
		}
		sched, err = GetSchedule(ctx, q, occ.ScheduleID)
		return err
	})
	if err != nil || occ == nil || occ.Status != "pending" || sched == nil {
		return false, err
	}
	bot, err := b.fetchBot(ctx, occ.BotID)
	if err != nil || bot == nil {
		return false, err
	}
	if !SupportedBaseKind(bot.Kind) {
		return false, b.Fail(ctx, sched, occ, "base_snapshot_unsupported_kind", "基準快照只支援 codex／agy bot", false)
	}
	if ok, err := b.admitFork(ctx, r, *occ, *sched); err != nil || !ok {
		return false, err
	}
	snap, err := b.snapshot(ctx, bot.ID)
	if err != nil {
		return false, err
	}
	if snap == nil {
		if state, _, ok := b.tracker.State(bot.ID); ok && state == "building" {
			r.setWait(ctx, *sched, occurrenceID, "base_building", db.Now())
		} else if msg, ok := b.tracker.RecentFailure(bot.ID); ok {
			return false, b.Fail(ctx, sched, occ, "base_snapshot_create_failed", "基準快照建立失敗（冷卻中，不重建），不在舊 context 執行："+msg, true)
		} else {
			b.SpawnEnsure(bot.ID, bot.ProjectID)
			r.setWait(ctx, *sched, occurrenceID, "base_building", db.Now())
		}
		return false, nil
	}
	host, err := b.botHost(ctx, bot.ID)
	if err != nil {
		return false, err
	}
	if host == localHost && bot.Kind == "codex" && snap.TranscriptPath != nil {
		if _, statErr := os.Stat(*snap.TranscriptPath); statErr != nil {
			return false, b.Fail(ctx, sched, occ, "base_snapshot_rollout_missing", fmt.Sprintf("基準 session %s 的對話檔已不存在（%s）", snap.SessionID, *snap.TranscriptPath), false)
		}
	}
	var busy int64
	if err := b.store.Read(func(q db.CoreConn) error {
		return scanCount(ctx, q, &busy, "SELECT COUNT(*) FROM turns WHERE conversation_id IN (SELECT id FROM conversations WHERE bot_id = ?) AND status IN ('queued','in_flight')", bot.ID)
	}); err != nil {
		return false, err
	}
	if busy > 0 {
		r.setWait(ctx, *sched, occurrenceID, "bot_busy", db.Now())
		return false, nil
	}
	active, err := b.activeRun(ctx, bot.ID)
	if err != nil {
		return false, err
	}
	if active != nil && matchesFork(occ.RunnerJSON, active.ID, snap) {
		var used int64
		if err := b.store.Read(func(q db.CoreConn) error {
			return scanCount(ctx, q, &used, "SELECT COUNT(*) FROM turns WHERE run_id = ?", active.ID)
		}); err != nil {
			return false, err
		}
		if used == 0 {
			if occ.AttemptStartedAt != nil && active.State == "running" {
				return r.EnqueueNow(ctx, occ.ID)
			}
			return b.finishFork(ctx, r, sched, occ, bot, active.ID, active.StartedAt)
		}
	}
	sid, src := snap.SessionID, bot.ID
	opts := ports.StartOpts{ForkSession: &sid, ForkSourceBot: &src}
	forkCtx, planned := start.ReserveForkRun(ctx)
	if err := b.store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, "UPDATE schedule_occurrences SET runner_json=json_set(CASE WHEN attempt_started_at IS NULL THEN '{}' ELSE runner_json END, '$."+dbview.ForkRunKey+"', json_object('id', ?, 'session', ?, 'locked_at', ?)) WHERE id=? AND status='pending' AND attempt_no=?", planned, snap.SessionID, snap.LockedAt, occ.ID, occ.AttemptNo)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errors.New("base dispatch: occurrence changed")
		}
		return nil
	}); err != nil {
		return false, err
	}
	began := db.Now()
	var runID ports.RunID
	if active != nil {
		opts.RequireIdle = true
		runID, err = b.life.RestartBotWith(forkCtx, ports.BotID(bot.ID), opts)
	} else {
		runID, err = b.life.StartBotWith(forkCtx, ports.BotID(bot.ID), opts)
	}
	if err != nil {
		var lc *ports.LcError
		if errors.As(err, &lc) && lc.Kind == ports.LcConflict {
			switch lc.Body["reason"] {
			case "not_idle", "no_longer_idle":
				r.setWait(ctx, *sched, occurrenceID, "bot_busy", db.Now())
				return false, nil
			case "base_fork_failed":
				code := "base_fork_failed"
				if lc.Body["code"] == agySQLite3Missing {
					code = agySQLite3Missing
				}
				return false, b.Fail(ctx, sched, occ, code, "agy 對話分岔失敗："+lc.Error(), code == "base_fork_failed")
			}
		}
		return false, b.Fail(ctx, sched, occ, "base_fork_start_failed", fmt.Sprintf("fork 重啟失敗：%v", err), true)
	}
	if runID != planned {
		return false, errors.New("base dispatch: unexpected fork run")
	}
	return b.finishFork(ctx, r, sched, occ, bot, runID, began)
}

func (b *BaseService) finishFork(ctx context.Context, r *Runner, sched *Schedule, occ *Occurrence, bot *db.Bot, runID, began string) (bool, error) {
	if occ.AttemptStartedAt == nil {
		if err := b.store.Write(ctx, func(q db.CoreConn) error {
			return MarkStarted(ctx, q, occ.ID, began)
		}); err != nil {
			return false, err
		}
	}
	if code, why, ok := b.waitRunning(ctx, runID); !ok {
		return false, b.Fail(ctx, sched, occ, code, why, true)
	}
	if bot.Kind == "agy" {
		b.spawnSweep(bot.ID)
	}
	return r.EnqueueNow(ctx, occ.ID)
}

func matchesFork(raw *string, id string, snap *Snapshot) bool {
	if raw == nil || snap == nil {
		return false
	}
	v, err := serdejson.DecodeAny(*raw)
	if err != nil {
		return false
	}
	m, _ := v.(map[string]any)
	fork, _ := m[dbview.ForkRunKey].(map[string]any)
	return fork["id"] == id && fork["session"] == snap.SessionID && fork["locked_at"] == snap.LockedAt
}

func stripForkedRun(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	v, err := serdejson.DecodeAny(*raw)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return raw, nil
	}
	if _, has := m[dbview.ForkRunKey]; !has {
		return raw, nil
	}
	delete(m, dbview.ForkRunKey)
	s, err := serdejson.MarshalSortedString(m)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (b *BaseService) admitFork(ctx context.Context, r *Runner, occ Occurrence, sched Schedule) (bool, error) {
	now := db.Now()
	switch r.window(ctx) {
	case windowHeld:
		r.setWaitFor(ctx, occ.ID, "maintenance_window", now)
		return false, nil
	case windowUnreadable:
		r.setWaitFor(ctx, occ.ID, "maintenance_unreadable", now)
		return false, nil
	case windowClear:
	}
	res := enqueueResult{occ: occ, sched: sched}
	err := b.store.Write(ctx, func(q db.CoreConn) error {
		_, ok, err := EligibleBotTx(ctx, q, occ.BotID, &sched.ProjectID)
		if err != nil || ok {
			return err
		}
		res.unavail = true
		res.changed, err = setBotUnavailable(ctx, q, occ.ID, now)
		return err
	})
	if err != nil {
		return false, err
	}
	if res.unavail {
		r.finishEnqueue(ctx, occ.ID, occ.BotID, false, false, res)
		return false, nil
	}
	return true, nil
}

func (b *BaseService) waitRunning(ctx context.Context, runID string) (string, string, bool) {
	deadline := time.Now().Add(b.timeout)
	for {
		var state string
		var ended *string
		var found bool
		if err := b.store.Read(func(q db.CoreConn) error {
			var err error
			found, err = scanOne(ctx, q, "SELECT state, ended_at FROM runs WHERE id = ?", []any{runID}, &state, &ended)
			return err
		}); err != nil {
			found = false
		}
		switch {
		case found && ended == nil && state == "running":
			return "", "", true
		case !found || ended != nil:
			return "base_fork_exited", "fork 出來的 bot 啟動後就結束了（基準 session 可能讀不到）", false
		}
		if !time.Now().Before(deadline) || !b.wait(ctx, b.poll) {
			return "base_fork_timeout", "fork 重啟後等不到 bot 就緒", false
		}
	}
}

func (b *BaseService) Fail(ctx context.Context, sched *Schedule, occ *Occurrence, code, why string, retryable bool) error {
	r := b.runner.Load()
	if r == nil {
		return errors.New("base fail: runner not attached")
	}
	now := db.Now()
	errText := code + "：" + why
	summary := schedcore.Summary(errText)
	var cur *Occurrence
	var retry *string
	err := b.store.Write(ctx, func(q db.CoreConn) error {
		var err error
		if cur, err = GetOccurrence(ctx, q, occ.ID); err != nil {
			return err
		}
		if cur == nil || cur.Status != "pending" || cur.AttemptNo != occ.AttemptNo {
			cur = nil
			return nil
		}
		if retryable {
			retry = RetryAt(sched, cur, "failed", now)
		}
		runner := cur.RunnerJSON
		if cur.AttemptStartedAt == nil || cur.RunnerJSON == nil {
			if runner, err = runnerSnapshot(ctx, q, cur.ID); err != nil {
				return err
			}
		}
		if runner, err = stripForkedRun(runner); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, "INSERT INTO schedule_attempts (occurrence_id, attempt_no, turn_id, reply_message_id, outcome, outcome_summary, finished_at, started_at, runner_json) VALUES (?,?,NULL,NULL,'failed',?,?,?,?)",
			cur.ID, cur.AttemptNo, summary, now, cur.AttemptStartedAt, runner); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, "UPDATE schedule_occurrences SET runner_json = ? WHERE id = ?", runner, cur.ID); err != nil {
			return err
		}
		if retry != nil {
			_, err = q.ExecContext(ctx, "UPDATE schedule_occurrences SET error = ?, waiting_reason = NULL, outcome = 'failed', outcome_summary = ?, next_retry_at = ?, attempt_no = attempt_no + 1, attempt_started_at = NULL, updated_at = ? WHERE id = ?",
				errText, summary, *retry, now, cur.ID)
			return err
		}
		return FinishOpen(ctx, q, cur.ID, "failed", errText, now)
	})
	if err != nil || cur == nil {
		return err
	}
	if retry == nil {
		r.notifyTerminal(ctx, *sched, cur.ID, "failed", &errText, cur.AttemptNo, cur.Source == "dry_run")
	} else {
		r.host.Emit(ctx, "schedules_changed", map[string]any{"project_id": sched.ProjectID, "id": sched.ID})
	}
	return nil
}
