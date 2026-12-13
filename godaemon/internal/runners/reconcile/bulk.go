package reconcile

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	sqlSupervisorBotID   = "SELECT bot_id FROM supervisors LIMIT 1"
	sqlSupervisorDesired = "SELECT desired_running FROM supervisors WHERE bot_id = ? LIMIT 1"

	supervisorWindow = 60 * time.Second
	supervisorPoll   = 5 * time.Second
)

type BulkDeps struct {
	Store          *db.CoreStore
	Lifecycle      Lifecycle
	Jobs           BackgroundJobs
	Events         Events
	Hosts          HostFences
	SupervisorLock SupervisorLock
}

type scopedRestart struct {
	scope Scope
	fence *ports.HostFence
}

func sameAuthority(a, b scopedRestart) bool {
	if a.scope != b.scope {
		return false
	}
	switch {
	case a.fence == nil && b.fence == nil:
		return true
	case a.fence != nil && b.fence != nil:
		return a.fence.SameAuthority(*b.fence)
	}
	return false
}

type running struct {
	batchID     string
	remaining   map[string]struct{}
	followups   []scopedRestart
	request     *scopedRestart
	followupAll bool
}

type bulkHooks struct {
	beforeLookup func(botID string)
	afterLookup  func(botID string)
}

type Bulk struct {
	deps   BulkDeps
	tasks  *tasks
	window time.Duration
	poll   time.Duration
	hooks  bulkHooks

	mu      sync.Mutex
	running *running
}

func NewBulk(deps BulkDeps) (*Bulk, error) {
	if deps.Store == nil || deps.Lifecycle == nil || deps.Jobs == nil || deps.Events == nil || deps.Hosts == nil || deps.SupervisorLock == nil {
		return nil, ErrNotReady
	}
	return &Bulk{deps: deps, tasks: newTasks(), window: supervisorWindow, poll: supervisorPoll}, nil
}

func (b *Bulk) ready() bool { return b != nil && b.tasks != nil }

func (b *Bulk) Close() {
	if b.ready() {
		b.tasks.close()
	}
}

func (b *Bulk) RunningBatch() (string, bool) {
	if !b.ready() {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running == nil {
		return "", false
	}
	return b.running.batchID, true
}

func (b *Bulk) authorityIsCurrent(ctx context.Context, r scopedRestart) bool {
	if r.fence == nil {
		return true
	}
	return r.fence.HostID == r.scope.Host && b.deps.Hosts.IsCurrent(ctx, *r.fence)
}

type freshBackgroundJobs interface {
	ReadOnce(ctx context.Context, run db.Run, kind string) (uint32, bool)
}

func (b *Bulk) candOf(ctx context.Context, run db.Run, bot db.Bot) (Cand, error) {
	notice := strOr(run.UpdateNotice)
	defaultSession := strOr(run.HerdrSession) == "default" || strOr(bot.HerdrSession) == "default"
	child := bot.ManagedBy == "child" || nonEmpty(bot.ParentBotID)
	hasUpdate := strings.TrimSpace(notice) != ""
	jobsUnreadable := false
	if run.AgentStatus == "idle" && hasUpdate && !child && !defaultSession {
		if bot.Kind == muse.Kind {
			fresh, ok := b.deps.Jobs.(freshBackgroundJobs)
			if !ok {
				jobsUnreadable = true
			} else if _, readOK := fresh.ReadOnce(ctx, run, bot.Kind); !readOK {
				jobsUnreadable = true
			}
		} else {
			b.deps.Jobs.Refresh(ctx, run, bot.Kind)
		}
	}
	var turn *db.Turn
	err := b.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		turn, err = db.InFlightTurn(ctx, q, run.ID)
		return err
	})
	if err != nil {
		return Cand{}, err
	}
	c := Cand{
		BotID:              bot.ID,
		Name:               bot.Name,
		Kind:               bot.Kind,
		ManagedBy:          bot.ManagedBy,
		Child:              child,
		State:              run.State,
		AgentStatus:        run.AgentStatus,
		HasUpdate:          hasUpdate,
		NeedsManualInstall: updatesByRestart(bot.Kind) && strings.Contains(notice, "需安裝"),
		TurnInFlight:       turn != nil,
		DefaultSession:     defaultSession,
		JobsUnreadable:     jobsUnreadable,
	}
	if n, ok := b.deps.Jobs.Known(run.ID); ok && !jobsUnreadable {
		c.BackgroundJobs = &n
	}
	return c, nil
}

func (b *Bulk) Candidates(ctx context.Context, scope *Scope) ([]Cand, error) {
	if !b.ready() {
		return nil, ErrNotReady
	}
	var runs []db.Run
	if err := b.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		runs, err = db.AllActiveRuns(ctx, q)
		return err
	}); err != nil {
		return nil, err
	}
	var out []Cand
	for _, run := range runs {
		bot, err := b.bot(ctx, run.BotID)
		if err != nil {
			return nil, err
		}
		if bot == nil || bot.DeletedAt != nil {
			continue
		}
		if scope != nil {
			if bot.Kind != scope.Kind && !(scope.Kind == "claude" && bot.Kind == kinds.MuseClaude) {
				continue
			}
			host, err := b.botHost(ctx, bot.ID)
			if err != nil {
				return nil, err
			}
			if host != scope.Host {
				continue
			}
		}
		c, err := b.candOf(ctx, run, *bot)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func (b *Bulk) bot(ctx context.Context, id string) (*db.Bot, error) {
	var bot *db.Bot
	err := b.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return bot, err
}

func (b *Bulk) activeRun(ctx context.Context, botID string) (*db.Run, error) {
	var run *db.Run
	err := b.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	return run, err
}

func (b *Bulk) botHost(ctx context.Context, botID string) (string, error) {
	var host string
	err := b.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		host, err = db.BotHost(ctx, q, botID)
		return err
	})
	return host, err
}

func (b *Bulk) recheck(ctx context.Context, botID string) (Skip, bool) {
	run, err := b.activeRun(ctx, botID)
	if err != nil {
		return unreadable(botID, "its active run", err), true
	}
	if run == nil {
		return SkipNoLongerPending, true
	}
	bot, err := b.bot(ctx, botID)
	if err != nil {
		return unreadable(botID, "the bot row", err), true
	}
	if bot == nil || bot.DeletedAt != nil {
		return SkipNoLongerPending, true
	}
	c, err := b.candOf(ctx, *run, *bot)
	if err != nil {
		return unreadable(botID, "its in-flight turn", err), true
	}
	if !IsCandidate(c) {
		return SkipNoLongerPending, true
	}
	return SkipReason(c)
}

func unreadable(botID, what string, err error) Skip {
	slog.Warn("could not read "+what+" at restart time; leaving the bot alone this batch", "bot", botID, "error", err)
	return SkipStateUnreadable
}

func skipRow(botID, name string, w Skip) map[string]any {
	return map[string]any{"bot_id": botID, "name": name, "reason": w.Code(), "reason_label": w.Label()}
}

func targetRows(ts []Target) []any {
	out := make([]any, 0, len(ts))
	for _, t := range ts {
		out = append(out, map[string]any{"bot_id": t.BotID, "name": t.Name})
	}
	return out
}

func candRows(cs []Cand) []any {
	ts := make([]Target, 0, len(cs))
	for _, c := range cs {
		ts = append(ts, Target{BotID: c.BotID, Name: c.Name})
	}
	return targetRows(ts)
}

func (b *Bulk) Spawn(ctx context.Context) (map[string]any, error) {
	return b.SpawnScoped(ctx, nil)
}

func (b *Bulk) SpawnScoped(ctx context.Context, scope *Scope) (map[string]any, error) {
	if !b.ready() {
		return nil, ErrNotReady
	}
	if scope == nil {
		return b.spawnRequest(ctx, nil)
	}
	return b.spawnRequest(ctx, &scopedRestart{scope: *scope})
}

func (b *Bulk) SpawnScopedFenced(ctx context.Context, scope Scope, fence ports.HostFence) (map[string]any, error) {
	if !b.ready() {
		return nil, ErrNotReady
	}
	f := fence
	return b.spawnRequest(ctx, &scopedRestart{scope: scope, fence: &f})
}

func supersededPlan(r scopedRestart) map[string]any {
	return map[string]any{
		"batch_id":       nil,
		"total":          0,
		"planned":        []any{},
		"skipped":        []any{},
		"restart_status": "superseded",
		"reason":         "superseded",
		"host":           r.scope.Host,
		"kind":           r.scope.Kind,
	}
}

func allRemaining(r *running, cs []Cand) bool {
	for _, c := range cs {
		if _, ok := r.remaining[c.BotID]; !ok {
			return false
		}
	}
	return true
}

func (b *Bulk) superseded(ctx context.Context, r *scopedRestart, when string) bool {
	if r == nil || b.authorityIsCurrent(ctx, *r) {
		return false
	}
	slog.Warn("scoped restart dropped because its host authority "+when, "kind", r.scope.Kind, "host", r.scope.Host)
	return true
}

func (b *Bulk) spawnRequest(ctx context.Context, request *scopedRestart) (map[string]any, error) {
	if b.superseded(ctx, request, "was superseded before candidate selection") {
		return supersededPlan(*request), nil
	}
	batchID := db.NewULID()
	for {
		b.mu.Lock()
		if b.running == nil {
			var req *scopedRestart
			if request != nil {
				cp := *request
				req = &cp
			}
			b.running = &running{batchID: batchID, request: req, remaining: map[string]struct{}{}}
			b.mu.Unlock()
			break
		}
		existing, runningScoped := b.running.batchID, b.running.request != nil
		b.mu.Unlock()
		if request == nil {
			if runningScoped {
				cands, err := b.Candidates(ctx, nil)
				if err != nil {
					return nil, err
				}
				goList, _ := Plan(cands)
				b.mu.Lock()
				r := b.running
				if r == nil {
					b.mu.Unlock()
					continue
				}
				if len(goList) > 0 && !allRemaining(r, goList) {
					r.followupAll = true
					id := r.batchID
					b.mu.Unlock()
					return map[string]any{"batch_id": id, "total": 0, "planned": []any{}, "skipped": []any{}, "already_running": true,
						"restart_status": "deferred", "behind_batch_id": id, "deferred": candRows(goList)}, nil
				}
				b.mu.Unlock()
			}
			return map[string]any{"batch_id": existing, "total": 0, "planned": []any{}, "skipped": []any{}, "already_running": true}, nil
		}
		cands, err := b.Candidates(ctx, &request.scope)
		if err != nil {
			return nil, err
		}
		if b.superseded(ctx, request, "changed during candidate selection") {
			return supersededPlan(*request), nil
		}
		goList, _ := Plan(cands)
		b.mu.Lock()
		r := b.running
		if r == nil {
			b.mu.Unlock()
			continue
		}
		coverageMatches := request.fence == nil || (r.request != nil && sameAuthority(*r.request, *request))
		if coverageMatches && len(goList) > 0 && allRemaining(r, goList) {
			id := r.batchID
			b.mu.Unlock()
			return map[string]any{"batch_id": id, "total": 0, "planned": []any{}, "skipped": []any{}, "already_running": true,
				"restart_status": "already_covered", "covered": candRows(goList)}, nil
		}
		dup := false
		for _, old := range r.followups {
			if sameAuthority(old, *request) {
				dup = true
				break
			}
		}
		if !dup {
			r.followups = append(r.followups, *request)
		}
		id := r.batchID
		b.mu.Unlock()
		return map[string]any{"batch_id": nil, "total": 0, "planned": []any{}, "skipped": []any{}, "restart_status": "deferred",
			"behind_batch_id": id, "deferred": candRows(goList)}, nil
	}
	handed := false
	defer func() {
		if !handed {
			b.release()
		}
	}()
	if b.superseded(ctx, request, "changed before candidate selection") {
		return supersededPlan(*request), nil
	}
	var scope *Scope
	if request != nil {
		scope = &request.scope
	}
	cands, err := b.Candidates(ctx, scope)
	if err != nil {
		return nil, err
	}
	if b.superseded(ctx, request, "changed during candidate selection") {
		return supersededPlan(*request), nil
	}
	goList, skipped := Plan(cands)
	supervisor, err := b.supervisorBotID(ctx)
	if err != nil {
		return nil, err
	}
	if b.superseded(ctx, request, "changed before dispatch") {
		return supersededPlan(*request), nil
	}
	ts := make([]Target, 0, len(goList))
	for _, c := range goList {
		ts = append(ts, Target{BotID: c.BotID, Name: c.Name})
	}
	targets := SupervisorLast(ts, supervisor)
	skippedRows := make([]any, 0, len(skipped))
	for _, s := range skipped {
		skippedRows = append(skippedRows, skipRow(s.Cand.BotID, s.Cand.Name, s.Why))
	}
	b.mu.Lock()
	if b.running != nil && b.running.batchID == batchID {
		b.running.remaining = make(map[string]struct{}, len(targets))
		for _, t := range targets {
			b.running.remaining[t.BotID] = struct{}{}
		}
	}
	b.mu.Unlock()
	if len(targets) > 0 {
		var authority *ports.HostFence
		if request != nil {
			authority = request.fence
		}
		forTask := append([]any(nil), skippedRows...)
		handed = b.tasks.spawn(func(ctx context.Context) {
			defer b.release()
			b.runBatch(ctx, batchID, targets, forTask, supervisor, authority)
		})
		if !handed {
			return nil, ErrNotReady
		}
	} else {
		b.release()
		handed = true
		emit(ctx, b.deps.Events, "bots_restart_done", map[string]any{"batch_id": batchID, "ok": []any{}, "failed": []any{}, "skipped": skippedRows})
	}
	return map[string]any{
		"batch_id":       batchID,
		"total":          len(targets),
		"planned":        targetRows(targets),
		"skipped":        skippedRows,
		"restart_status": "started",
	}, nil
}

func (b *Bulk) release() {
	b.mu.Lock()
	r := b.running
	b.running = nil
	b.mu.Unlock()
	if r == nil || (len(r.followups) == 0 && !r.followupAll) {
		return
	}
	followups, all := r.followups, r.followupAll
	if !b.tasks.spawn(func(ctx context.Context) {
		if all {
			plan, err := b.spawnRequest(ctx, nil)
			if err != nil {
				slog.Warn("deferred unscoped restart could not start", "error", err)
			} else {
				slog.Info("deferred unscoped restart started", "status", plan["restart_status"], "batch", plan["batch_id"])
			}
		}
		b.runFollowups(ctx, followups)
	}) {
		slog.Warn("restart batch ended after shutdown; deferred restarts were dropped", "n", len(followups), "all", all)
	}
}

func (b *Bulk) runFollowups(ctx context.Context, followups []scopedRestart) {
	var seen []scopedRestart
	for _, request := range followups {
		dup := false
		for _, old := range seen {
			if sameAuthority(old, request) {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		req := request
		plan, err := b.spawnRequest(ctx, &req)
		switch {
		case err != nil:
			slog.Warn("deferred scoped restart could not start", "kind", request.scope.Kind, "host", request.scope.Host, "error", err)
		case plan["restart_status"] == "superseded":
			slog.Warn("deferred scoped restart dropped because its host authority changed", "kind", request.scope.Kind, "host", request.scope.Host, "status", "superseded")
		default:
			slog.Info("deferred scoped restart started", "kind", request.scope.Kind, "host", request.scope.Host, "status", plan["restart_status"], "batch", plan["batch_id"])
		}
		seen = append(seen, request)
	}
}

func (b *Bulk) markReached(batchID, botID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running != nil && b.running.batchID == batchID {
		delete(b.running.remaining, botID)
	}
}

type restarted struct {
	runID string
	busy  Skip
	err   error
}

func (b *Bulk) runBatch(ctx context.Context, batchID string, targets []Target, skipped []any, supervisor *string, authority *ports.HostFence) {
	total := len(targets)
	ok := make([]any, 0)
	failed := make([]any, 0)
	progress := func(index int, t Target, extra map[string]any) {
		ev := map[string]any{"batch_id": batchID, "index": index, "total": total, "bot_id": t.BotID, "name": t.Name}
		for k, v := range extra {
			ev[k] = v
		}
		emit(ctx, b.deps.Events, "bots_restart_progress", ev)
	}
	skipNow := func(index int, t Target, why Skip) {
		progress(index, t, map[string]any{"status": "skipped", "reason": why.Code(), "reason_label": why.Label()})
		skipped = append(skipped, skipRow(t.BotID, t.Name, why))
	}
	stale := func(msg string, t Target) bool {
		if authority == nil || b.deps.Hosts.IsCurrent(ctx, *authority) {
			return false
		}
		slog.Warn(msg, "bot", t.Name, "host", authority.HostID, "reason", SkipHostSuperseded.Code())
		return true
	}
	for i, t := range targets {
		index := i + 1
		b.markReached(batchID, t.BotID)
		if stale("skipped at restart time because the scoped host authority changed", t) {
			skipNow(index, t, SkipHostSuperseded)
			continue
		}
		if why, skip := b.recheck(ctx, t.BotID); skip {
			slog.Info("skipped at restart time: its state changed after the plan", "bot", t.Name, "reason", why.Code())
			skipNow(index, t, why)
			continue
		}
		if stale("skipped after rechecking bot state because the scoped host authority changed", t) {
			skipNow(index, t, SkipHostSuperseded)
			continue
		}
		progress(index, t, map[string]any{"status": "restarting"})
		if stale("skipped before restart because the scoped host authority changed", t) {
			skipNow(index, t, SkipHostSuperseded)
			continue
		}
		res := b.restartResuming(ctx, t.BotID, authority)
		switch {
		case res.busy.Valid():
			if res.busy == SkipHostSuperseded {
				slog.Warn("skipped under the bot lock because the scoped host authority changed", "bot", t.Name, "reason", res.busy.Code())
			} else {
				slog.Info("skipped under the bot lock: it got busy after the recheck", "bot", t.Name, "reason", res.busy.Code())
			}
			skipNow(index, t, res.busy)
		case res.err == nil:
			slog.Info("restarted for the claude update (resumed)", "bot", t.Name, "run", res.runID)
			ok = append(ok, map[string]any{"bot_id": t.BotID, "name": t.Name, "run_id": res.runID})
			progress(index, t, map[string]any{"status": "ok"})
		default:
			msg := res.err.Error()
			slog.Warn("restart for the claude update failed", "bot", t.Name, "error", msg)
			b.settleFailedRestart(ctx, t.BotID)
			botID := t.BotID
			if _, _, err := supervisorinbox.PushInbox(ctx, b.deps.Store, "bot_restart_failed:"+batchID+":"+t.BotID, "bot_restart_failed", nil, &botID, nil,
				map[string]any{"batch_id": batchID, "bot_id": t.BotID, "name": t.Name, "error": msg}); err != nil {
				slog.Warn("could not tell the supervisor about a failed restart", "bot", t.Name, "error", err)
			}
			failed = append(failed, map[string]any{"bot_id": t.BotID, "name": t.Name, "error": msg})
			progress(index, t, map[string]any{"status": "failed", "error": msg})
		}
		emit(ctx, b.deps.Events, "bot_changed", map[string]any{"bot_id": t.BotID})
		if supervisor != nil && *supervisor == t.BotID {
			id, name := t.BotID, t.Name
			b.tasks.spawn(func(ctx context.Context) { b.verifySupervisorBack(ctx, id, name, batchID) })
		}
	}
	emit(ctx, b.deps.Events, "bots_restart_done", map[string]any{"batch_id": batchID, "ok": ok, "failed": failed, "skipped": skipped})
}

type dueKind uint8

const (
	dueInvalid dueKind = iota
	dueRestarted
	dueNotYet
	dueDropped
)

type DueOutcome struct {
	kind   dueKind
	Reason string
}

func (d DueOutcome) Restarted() bool { return d.kind == dueRestarted }
func (d DueOutcome) NotYet() bool    { return d.kind == dueNotYet }
func (d DueOutcome) Dropped() bool   { return d.kind == dueDropped }

func (b *Bulk) RestartOneWhenDue(ctx context.Context, botID string) DueOutcome {
	if !b.ready() {
		return DueOutcome{kind: dueNotYet, Reason: "not_ready"}
	}
	if why, skip := b.recheck(ctx, botID); skip {
		switch why {
		case SkipNoLongerPending:
			return DueOutcome{kind: dueDropped, Reason: "no_longer_pending"}
		case SkipChild:
			return DueOutcome{kind: dueDropped, Reason: "child"}
		}
		return DueOutcome{kind: dueNotYet, Reason: why.Code()}
	}
	res := b.restartResuming(ctx, botID, nil)
	switch {
	case res.busy == SkipChild || res.busy == SkipNoLongerPending:
		return DueOutcome{kind: dueDropped, Reason: "no_longer_pending"}
	case res.busy.Valid():
		return DueOutcome{kind: dueNotYet, Reason: res.busy.Code()}
	case res.err != nil:
		slog.Warn("scheduled update restart failed; dropping the schedule", "bot", botID, "error", res.err)
		return DueOutcome{kind: dueDropped, Reason: "restart_failed"}
	}
	return DueOutcome{kind: dueRestarted}
}

func (b *Bulk) restartResuming(ctx context.Context, botID string, authority *ports.HostFence) restarted {
	if b.hooks.beforeLookup != nil {
		b.hooks.beforeLookup(botID)
	}
	bot, err := b.bot(ctx, botID)
	if b.hooks.afterLookup != nil {
		b.hooks.afterLookup(botID)
	}
	switch {
	case err != nil:
		return restarted{err: fmt.Errorf("讀不到 bot 的類別，這次沒有動它（重啟要靠它決定走哪一條路）：%w", err)}
	case bot == nil:
		return restarted{busy: SkipNoLongerPending}
	case bot.ManagedBy == "child" || nonEmpty(bot.ParentBotID):
		return restarted{busy: SkipChild}
	}
	if authority != nil && !b.deps.Hosts.IsCurrent(ctx, *authority) {
		return restarted{busy: SkipHostSuperseded}
	}
	opts := ports.StartOpts{ResumeNative: true, RequireIdle: true, RefuseBackgroundJobs: true}
	runID, err := b.deps.Lifecycle.RestartBot(ctx, botID, opts, authority)
	if err == nil {
		return restarted{runID: runID}
	}
	if skip, ok := busySkip(err); ok {
		return restarted{busy: skip}
	}
	return restarted{err: errors.New(why(err))}
}

func busySkip(err error) (Skip, bool) {
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
		return Skip{}, false
	}
	reason, _ := lc.Body["reason"].(string)
	if reason == "host_superseded" {
		return SkipHostSuperseded, true
	}
	if reason != "not_idle" {
		return Skip{}, false
	}
	busy, _ := lc.Body["busy"].(string)
	if rest, ok := strings.CutPrefix(busy, "background_jobs:"); ok {
		if n, ok := parseU32(rest); ok {
			return SkipBackgroundJobs(n), true
		}
	}
	switch busy {
	case "working":
		return SkipWorking, true
	case "blocked":
		return SkipBlocked, true
	case "turn_in_flight":
		return SkipTurnInFlight, true
	case "not_running":
		return SkipNotRunning, true
	case "background_jobs":
		if n, ok := asU32(lc.Body["background_jobs"]); ok && n > 0 {
			return SkipBackgroundJobs(n), true
		}
	}
	return SkipUnknownStatus, true
}

func parseU32(s string) (uint32, bool) {
	s = strings.TrimPrefix(s, "+")
	if s == "" {
		return 0, false
	}
	var n uint64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + uint64(c-'0')
		if n > 1<<32-1 {
			return 0, false
		}
	}
	return uint32(n), true
}

func asU32(v any) (uint32, bool) {
	var n uint64
	switch x := v.(type) {
	case json.Number:
		u, err := strconv.ParseUint(x.String(), 10, 32)
		if err != nil {
			return 0, false
		}
		n = u
	case int:
		if x < 0 {
			return 0, false
		}
		n = uint64(x)
	case int64:
		if x < 0 {
			return 0, false
		}
		n = uint64(x)
	case uint32:
		n = uint64(x)
	case uint64:
		n = x
	case float64:
		if x < 0 || x != float64(uint64(x)) {
			return 0, false
		}
		n = uint64(x)
	default:
		return 0, false
	}
	if n > 1<<32-1 {
		return 0, false
	}
	return uint32(n), true
}

func why(err error) string {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return err.Error()
	}
	switch lc.Kind {
	case ports.LcNotFound:
		return "找不到 " + lc.Message
	case ports.LcUpstream, ports.LcBad:
		return lc.Message
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
	}
	for _, k := range []string{"reason", "message"} {
		if v, ok := lc.Body[k]; ok {
			if s, ok := v.(string); ok {
				return s
			}
			break
		}
	}
	if s, err := serdejson.MarshalSortedString(lc.Body); err == nil {
		return s
	}
	return lc.Error()
}

func (b *Bulk) supervisorBotID(ctx context.Context) (*string, error) {
	var id sql.NullString
	found := false
	err := b.deps.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlSupervisorBotID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	if !found || !id.Valid || id.String == "" {
		return nil, nil
	}
	return &id.String, nil
}

func (b *Bulk) settleFailedRestart(ctx context.Context, botID string) {
	run, runErr := b.activeRun(ctx, botID)
	bot, botErr := b.bot(ctx, botID)
	if runErr != nil || botErr != nil {
		slog.Warn("could not read the run after a failed restart; leaving it for reconcile", "bot", botID, "error", errors.Join(runErr, botErr))
		return
	}
	if run == nil || bot == nil {
		return
	}
	if !b.deps.Lifecycle.RunAlive(ctx, *run, *bot) {
		slog.Warn("restart failed and left a run with no live pane; ending it", "bot", bot.Name, "run", run.ID)
		b.deps.Lifecycle.MarkRunExited(ctx, run.ID, "restart for the claude update failed")
		b.deps.Lifecycle.EmitBotStatus(ctx, botID)
	}
}

func (b *Bulk) verifySupervisorBack(ctx context.Context, botID, name, batchID string) {
	var waited time.Duration
	for waited < b.window {
		t := time.NewTimer(b.poll)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		waited += b.poll
		if !b.supervisorStillWanted(ctx, botID) {
			slog.Info("supervisor restart verification dropped: the supervisor is no longer wanted running (user stop or re-setup)", "bot", name)
			return
		}
		if b.supervisorIsBack(ctx, botID) {
			slog.Info("supervisor is back after the update restart", "bot", name, "secs", int64(waited/time.Second))
			return
		}
	}
	slog.Warn("supervisor did not come back within 60s of the update restart; starting it once more", "bot", name)
	b.settleFailedRestart(ctx, botID)
	unlock, err := b.deps.SupervisorLock.LockSupervisor(ctx)
	if err != nil {
		slog.Warn("supervisor restart retry cancelled: could not take the supervisor lock", "bot", name, "error", err)
		return
	}
	defer unlock()
	if !b.supervisorStillWanted(ctx, botID) {
		slog.Info("supervisor restart retry cancelled: the supervisor is no longer wanted running", "bot", name)
		return
	}
	var retryErr error
	run, err := b.activeRun(ctx, botID)
	if err != nil || run == nil {
		_, retryErr = b.deps.Lifecycle.StartBot(ctx, botID, ports.StartOpts{ResumeNative: true})
		if retryErr != nil {
			retryErr = errors.New(why(retryErr))
		}
	}
	var errText any
	if retryErr != nil {
		errText = retryErr.Error()
	}
	slog.Info("supervisor restart retry finished", "bot", name, "ok", retryErr == nil, "error", errText)
	id := botID
	if _, _, err := supervisorinbox.PushInbox(ctx, b.deps.Store, "supervisor_restart_retry:"+batchID, "supervisor_restart_retry", nil, &id, nil,
		map[string]any{"batch_id": batchID, "bot_id": botID, "name": name, "ok": retryErr == nil, "error": errText}); err != nil {
		slog.Warn("could not record the supervisor restart retry", "bot", name, "error", err)
	}
	emit(ctx, b.deps.Events, "bot_changed", map[string]any{"bot_id": botID})
}

func (b *Bulk) supervisorStillWanted(ctx context.Context, botID string) bool {
	var desired int64
	found := false
	err := b.deps.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlSupervisorDesired, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			if err := rows.Scan(db.StrictDests(&desired)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		slog.Warn("could not read the supervisor's intent; not starting it from the delayed verifier", "bot", botID, "error", err)
		return false
	}
	return found && desired != 0
}

func (b *Bulk) supervisorIsBack(ctx context.Context, botID string) bool {
	run, err := b.activeRun(ctx, botID)
	if err != nil || run == nil || run.State != "running" {
		return false
	}
	bot, err := b.bot(ctx, botID)
	if err != nil || bot == nil {
		return false
	}
	return b.deps.Lifecycle.RunAlive(ctx, *run, *bot)
}
