package idlesleep

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func readQ[T any](d Deps, fn func(q db.CoreConn) (T, error)) (T, error) {
	var out T
	err := d.Store.Read(func(q db.CoreConn) error {
		var err error
		out, err = fn(q)
		return err
	})
	return out, err
}

func (d Deps) activeRun(ctx context.Context, botID string) (*db.Run, error) {
	return readQ(d, func(q db.CoreConn) (*db.Run, error) { return db.ActiveRun(ctx, q, botID) })
}

func (d Deps) candFor(ctx context.Context, run db.Run, sup map[string]bool) (*Cand, error) {
	bot, err := readQ(d, func(q db.CoreConn) (*db.Bot, error) { return db.Fetch[db.Bot](ctx, q, run.BotID) })
	if err != nil {
		return nil, err
	}
	if bot == nil || bot.DeletedAt != nil {
		return nil, nil
	}
	host, err := readQ(d, func(q db.CoreConn) (string, error) { return db.BotHost(ctx, q, bot.ID) })
	if err != nil {
		return nil, err
	}
	seen, err := lastActivity(ctx, d.Store, bot.ID, run)
	if err != nil {
		return nil, err
	}
	expertAdvisor := false
	if bot.Role != nil && *bot.Role == "advisor" {
		p, err := readQ(d, func(q db.CoreConn) (*db.Project, error) { return db.ProjectByID(ctx, q, bot.ProjectID) })
		if err != nil {
			return nil, err
		}
		expertAdvisor = p != nil && (p.Mode == "expert" || p.WorkMode != 0)
	}
	share, err := readQ(d, func(q db.CoreConn) (bool, error) { return db.IsShareBot(ctx, q, bot.ID) })
	if err != nil {
		return nil, err
	}
	inFlight, err := readQ(d, func(q db.CoreConn) (*db.Turn, error) { return db.InFlightTurn(ctx, q, run.ID) })
	if err != nil {
		return nil, err
	}
	queued, err := readQ(d, func(q db.CoreConn) (*db.Turn, error) { return db.QueuedTurnForBot(ctx, q, bot.ID) })
	if err != nil {
		return nil, err
	}
	open, err := hasOpenAssignment(ctx, d.Store, bot.ID)
	if err != nil {
		return nil, err
	}
	kids, err := hasLiveChildren(ctx, d.Store, bot.ID)
	if err != nil {
		return nil, err
	}
	return &Cand{
		BotID:           bot.ID,
		Name:            bot.Name,
		ManagedBy:       bot.ManagedBy,
		IsSupervisor:    sup[bot.ID],
		IsPrimary:       bot.IsPrimary != 0,
		IsShareBot:      share,
		IsExpertAdvisor: expertAdvisor,
		State:           run.State,
		AgentStatus:     run.AgentStatus,
		TurnInFlight:    inFlight != nil,
		QueuedTurn:      queued != nil,
		OpenAssignment:  open,
		LiveChildren:    kids,
		Resumable:       resumable(bot.Kind, run.NativeSessionID, run.TranscriptPath, host == "local", d.pathExists(ctx)),
		IdleMinutes:     minutesSince(seen, time.Now()),
	}, nil
}

func (d Deps) candidatesWith(ctx context.Context, sup map[string]bool) ([]Cand, error) {
	runs, err := readQ(d, func(q db.CoreConn) ([]db.Run, error) { return db.AllActiveRuns(ctx, q) })
	if err != nil {
		return nil, err
	}
	var out []Cand
	for _, run := range runs {
		c, err := d.candFor(ctx, run, sup)
		switch {
		case err != nil:
			slog.Warn("idle sweep: could not read this bot's state; keeping it warm this round", "bot", run.BotID, "error", err)
		case c != nil:
			out = append(out, *c)
		}
	}
	return out, nil
}

func (d Deps) Candidates(ctx context.Context) ([]Cand, error) {
	sup, err := supervisorBotIDs(ctx, d.Store)
	if err != nil {
		return nil, err
	}
	return d.candidatesWith(ctx, sup)
}

func (d Deps) inspectBackground(ctx context.Context, run db.Run) BackgroundWork {
	ictx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	done := make(chan BackgroundWork, 1)
	go func() {
		defer gosafe.Recover("idlesleep.Deps.inspectBackground")
		done <- d.inspectBackgroundInner(ictx, run)
	}()
	select {
	case w := <-done:
		return w
	case <-ictx.Done():
		return unknownWork(fmt.Sprintf("問 herdr／ps 超過 %d 秒沒有回應", int64(inspectTimeout/time.Second)))
	}
}

func (d Deps) inspectBackgroundInner(ctx context.Context, run db.Run) BackgroundWork {
	pane := ""
	if run.PaneID != nil {
		pane = strings.TrimSpace(*run.PaneID)
	}
	if pane == "" {
		return unknownWork("這個 run 沒有 pane id")
	}
	if d.Panes == nil {
		return unknownWork(ErrNoHerdrClient.Error())
	}
	shell, err := d.Panes.PaneShell(ctx, run, pane)
	if errors.Is(err, ErrNoHerdrClient) {
		return unknownWork(ErrNoHerdrClient.Error())
	}
	if err != nil {
		return unknownWork("herdr pane.process_info 失敗：" + err.Error())
	}
	if shell.ShellPID == nil {
		return unknownWork(fmt.Sprintf("herdr 沒有回 pane %s 的 shell_pid", pane))
	}
	host, err := readQ(d, func(q db.CoreConn) (string, error) { return db.BotHost(ctx, q, run.BotID) })
	if err != nil {
		return unknownWork("讀不到這顆 bot 所在的主機：" + err.Error())
	}
	if d.Probes == nil {
		return judgeBackground("", errors.New("no process probe"), int32(*shell.ShellPID))
	}
	tree, err := d.Probes.ProcessDump(ctx, ports.HostID(host))
	return judgeBackground(tree, err, int32(*shell.ShellPID))
}

func (d Deps) say(ctx context.Context, botID, text string) {
	if d.Turns == nil {
		return
	}
	conv, err := db.EnsureConversationID(ctx, d.Store, botID)
	if err != nil {
		return
	}
	_, _ = d.Turns.InsertMessage(ctx, conv, nil, "system", text, "system", false, nil)
}

func unreadable(c Cand, what string, err error) {
	slog.Warn("idle sweep: could not re-read the evidence right before stopping; keeping the bot warm and retrying next round", "bot", c.Name, "what", what, "error", err)
}

func (d Deps) sleepOne(ctx context.Context, c Cand, threshold int64) {
	guard, err := d.Locks.LockBot(ctx, ports.BotID(c.BotID))
	if err != nil {
		return
	}
	defer guard.Unlock()
	run, err := d.activeRun(ctx, c.BotID)
	if err != nil {
		unreadable(c, "active run", err)
		return
	}
	if run == nil {
		return
	}
	sup, err := supervisorBotIDs(ctx, d.Store)
	if err != nil {
		unreadable(c, "supervisor ids", err)
		return
	}
	fresh, err := d.candFor(ctx, *run, sup)
	if err != nil {
		unreadable(c, "bot state", err)
		return
	}
	if fresh == nil {
		return
	}
	fresh.BackgroundShell = c.BackgroundShell
	if why := Decide(*fresh, threshold); why != SkipNone {
		slog.Info("idle sweep: the bot is no longer idle; leaving it running", "bot", c.Name, "why", why.Code())
		return
	}
	if observedBusy(*run) {
		slog.Info("idle sweep: the last status event said the bot is busy even though the DB says idle; leaving it running", "bot", c.Name)
		return
	}
	if n, ok := d.backgroundJobsKnown(run.ID); ok && n > 0 {
		slog.Info("idle sweep: the background-work account changed before stopping; leaving the bot running", "bot", c.Name, "background_jobs", n)
		return
	}
	if err := markAsleep(ctx, d.Store, *fresh, run.NativeSessionID); err != nil {
		slog.Warn("could not record the sleep; leaving the bot running", "bot", c.Name, "error", err)
		return
	}
	d.raceHit("idle_sleep.marked", c.BotID)
	if observedBusy(*run) {
		slog.Info("idle sweep: the bot started working right before the stop; leaving it running", "bot", c.Name)
		clearAsleep(ctx, d.Store, c.BotID)
		return
	}
	_, err = d.Turns.StopBotLockedIfIdle(ctx, guard)
	var lc *ports.LcError
	switch {
	case err == nil:
		slog.Info("idle bot put to sleep; only its resumable session is kept", "bot", c.Name, "idle_minutes", c.IdleMinutes)
		d.say(ctx, c.BotID, fmt.Sprintf("AGM 巡到這顆已經 %d 分鐘沒有動作，先把它收起來省記憶體（只留下可以 `--resume` 接回來的 session）。下次送訊息或按啟動會自動把同一段對話叫醒。", c.IdleMinutes))
		d.emit("bot_changed", map[string]any{"bot_id": c.BotID, "asleep": true})
	case errors.As(err, &lc) && lc.Kind == ports.LcUncommitted:
		slog.Warn("idle bot stopped but its run could not be recorded as stopped yet; keeping it marked asleep while the retry records it", "bot", c.Name, "error", err)
		d.emit("bot_changed", map[string]any{"bot_id": c.BotID, "asleep": true})
	default:
		now, rerr := d.activeRun(ctx, c.BotID)
		if rerr == nil && now != nil && now.State == "running" {
			slog.Warn("could not stop the idle bot; it stays running", "bot", c.Name, "error", err)
			clearAsleep(ctx, d.Store, c.BotID)
			return
		}
		state := "unreadable"
		if rerr == nil {
			state = "none"
			if now != nil {
				state = now.State
			}
		}
		slog.Warn("the idle stop could not be confirmed; keeping the bot marked asleep until the run settles", "bot", c.Name, "error", err, "state", state)
		d.emit("bot_changed", map[string]any{"bot_id": c.BotID, "asleep": true})
	}
}

func (d Deps) Wake(ctx context.Context, botID, why string) (bool, error) {
	guard, err := d.Locks.LockBot(ctx, ports.BotID(botID))
	if err != nil {
		return false, err
	}
	defer guard.Unlock()
	return d.WakeLocked(ctx, guard, why)
}

func (d Deps) WakeLocked(ctx context.Context, guard ports.BotLockGuard, why string) (bool, error) {
	botID := string(guard.BotID())
	m, err := readAsleep(ctx, d.Store, botID)
	if err != nil {
		return false, err
	}
	if m == nil {
		return false, nil
	}
	run, err := d.activeRun(ctx, botID)
	if err != nil {
		return false, err
	}
	if run != nil {
		if run.State == "running" {
			clearAsleep(ctx, d.Store, botID)
		}
		return false, nil
	}
	opts := ports.StartOpts{ResumeNative: true, ResumeRequired: true}
	if m.Session != nil && strings.TrimSpace(*m.Session) != "" {
		opts.ResumeSession = m.Session
	}
	runID, err := d.Turns.StartBotLockedWith(ctx, guard, opts)
	if err == nil {
		slog.Info("woke a sleeping bot with --resume", "bot", botID, "run", runID, "why", why)
		d.say(ctx, botID, fmt.Sprintf("閒置 %d 分鐘被收起來，現在因為「%s」用 `--resume` 接回原本的 session 叫醒。", m.IdleMinutes, why))
		d.emit("bot_changed", map[string]any{"bot_id": botID, "asleep": false})
		return true, nil
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "cannot_resume" {
		slog.Warn("could not wake a sleeping bot", "bot", botID, "why", why, "error", err)
		return false, err
	}
	reason, _ := lc.Body["resume_reason"].(string)
	if reason == "" {
		reason = "unknown"
	}
	runID, err = d.Turns.StartBotLockedWith(ctx, guard, ports.StartOpts{})
	if err != nil {
		slog.Warn("could not wake a sleeping bot", "bot", botID, "why", why, "error", err)
		return false, err
	}
	slog.Warn("woke a sleeping bot, but its old session could not be resumed", "bot", botID, "run", runID, "why", why, "reason", reason)
	d.say(ctx, botID, fmt.Sprintf("閒置 %d 分鐘被收起來，現在因為「%s」叫醒——但原本那段對話接不回來（%s），這是一段**新的**對話。", m.IdleMinutes, why, reason))
	d.emit("bot_changed", map[string]any{"bot_id": botID, "asleep": false})
	return true, nil
}

func (d Deps) sweep(ctx context.Context, threshold int64) {
	if ctx.Err() != nil {
		return
	}
	sup, err := supervisorBotIDs(ctx, d.Store)
	if err != nil {
		slog.Warn("idle sweep could not read who the supervisors are; skipping this round", "error", err)
		return
	}
	cands, err := d.candidatesWith(ctx, sup)
	if err != nil {
		slog.Warn("idle sweep could not read the fleet", "error", err)
		return
	}
	for _, c := range cands {
		if Decide(c, threshold) != SkipNone {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		run, err := d.activeRun(ctx, c.BotID)
		if err != nil {
			unreadable(c, "active run", err)
			continue
		}
		if run == nil {
			continue
		}
		f, err := d.candFor(ctx, *run, sup)
		if err != nil {
			unreadable(c, "bot state", err)
			continue
		}
		if f == nil || Decide(*f, threshold) != SkipNone {
			continue
		}
		if n, ok := d.backgroundJobsKnown(run.ID); ok && n > 0 {
			slog.Info("idle sweep: the web shows background work for this bot; leaving it alone", "bot", run.BotID, "background_jobs", n)
			continue
		}
		switch w := d.inspectBackground(ctx, *run); w.Kind {
		case BackgroundNone:
		case BackgroundRunning:
			slog.Info("idle sweep: pane still has background work; leaving it alone", "bot", run.BotID, "procs", w.Procs)
			f.BackgroundShell = true
		case BackgroundUnknown:
			slog.Warn("idle sweep: could not tell whether the pane has background work; keeping the bot warm and retrying next round", "bot", run.BotID, "reason", w.Reason)
			continue
		}
		d.raceHit("idle_sleep_before_sleep_one", c.BotID)
		if Decide(*f, threshold) == SkipNone {
			d.sleepOne(ctx, *f, threshold)
		}
	}
}

func (d Deps) Tick(ctx context.Context, spawn func(func())) {
	if ctx.Err() != nil {
		return
	}
	threshold := IdleMinutes()
	if threshold <= 0 {
		return
	}
	now := time.Now()
	lastSweep.mu.Lock()
	var last *time.Time
	if lastSweep.set {
		at := lastSweep.at
		last = &at
	}
	if !sweepDue(last, now) {
		lastSweep.mu.Unlock()
		return
	}
	g := takeSweepGuard()
	if g == nil {
		lastSweep.mu.Unlock()
		return
	}
	lastSweep.at, lastSweep.set = now, true
	lastSweep.mu.Unlock()
	spawn(func() {
		runSweepTask(ctx, g, func(rctx context.Context) { d.sweep(rctx, threshold) }, SweepTimeout)
	})
}
