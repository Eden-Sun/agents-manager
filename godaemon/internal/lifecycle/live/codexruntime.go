package live

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/resumecontext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	fastFollowLimit = 1024
	sweepBatch      = 500
	fullWarnEvery   = time.Hour
	sweepEvery      = 30 * time.Second
)

var errRuntimeNotWritten = errors.New("runs row not updated")

type Emitter interface {
	BotChanged(ctx context.Context, botID string)
	BotStatus(ctx context.Context, botID string)
}

type Runtime struct {
	store  *db.CoreStore
	emit   Emitter
	edges  *FastEdges
	before func(ctx context.Context, runID string) error
}

func NewRuntime(store *db.CoreStore, emit Emitter) *Runtime {
	return &Runtime{store: store, emit: emit, edges: NewFastEdges(fastFollowLimit)}
}

type fastEdge struct {
	attempted bool
	runtime   bool
	warned    bool
}

type FastEdges struct {
	mu           sync.Mutex
	m            map[string]*fastEdge
	limit        int
	sweeper      bool
	lastFullWarn time.Time
}

type fastOutcome struct {
	follow       bool
	startSweeper bool
	full         bool
}

func NewFastEdges(limit int) *FastEdges {
	return &FastEdges{m: map[string]*fastEdge{}, limit: limit}
}

func (e *FastEdges) observeRuntimeLocked(run string, runtime, matchesScreen bool) {
	edge, ok := e.m[run]
	if !ok {
		return
	}
	if matchesScreen || edge.runtime != runtime {
		edge.attempted = runtime
		edge.runtime = runtime
	}
}

func (e *FastEdges) attemptLocked(run string, fast, runtime bool) fastOutcome {
	e.observeRuntimeLocked(run, runtime, false)
	if edge, ok := e.m[run]; ok {
		if edge.attempted == fast {
			return fastOutcome{}
		}
		edge.attempted = fast
		return fastOutcome{follow: true}
	}
	if len(e.m) >= e.limit {
		return fastOutcome{full: true}
	}
	e.m[run] = &fastEdge{attempted: fast, runtime: runtime}
	start := !e.sweeper
	e.sweeper = true
	return fastOutcome{follow: true, startSweeper: start}
}

func (e *FastEdges) finishSweeperIfEmptyLocked() bool {
	if len(e.m) > 0 {
		return false
	}
	e.sweeper = false
	return true
}

func (e *FastEdges) shouldWarnFullLocked(now time.Time) bool {
	if !e.lastFullWarn.IsZero() && now.Sub(e.lastFullWarn) < fullWarnEvery {
		return false
	}
	e.lastFullWarn = now
	return true
}

func (e *FastEdges) sweepFinished(ctx context.Context, store *db.CoreStore) int {
	e.mu.Lock()
	ids := make([]string, 0, len(e.m))
	for id := range e.m {
		ids = append(ids, id)
	}
	e.mu.Unlock()
	removed := 0
	for start := 0; start < len(ids); start += sweepBatch {
		chunk := ids[start:min(start+sweepBatch, len(ids))]
		active, err := activeRunIDs(ctx, store, chunk)
		if err != nil {
			continue
		}
		e.mu.Lock()
		for _, id := range chunk {
			if _, ok := e.m[id]; ok && !active[id] {
				delete(e.m, id)
				removed++
			}
		}
		e.mu.Unlock()
	}
	return removed
}

func activeRunIDs(ctx context.Context, store *db.CoreStore, ids []string) (map[string]bool, error) {
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", ")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	query := "SELECT id FROM runs WHERE state IN ('starting','running','stopping') AND id IN (" + placeholders + ")"
	active := map[string]bool{}
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			active[id] = true
		}
		return rows.Err()
	})
	return active, err
}

func (e *FastEdges) runSweeper(ctx context.Context, store *db.CoreStore) {
	for {
		t := time.NewTimer(sweepEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			e.mu.Lock()
			e.sweeper = false
			e.mu.Unlock()
			return
		case <-t.C:
		}
		e.sweepFinished(ctx, store)
		e.mu.Lock()
		done := e.finishSweeperIfEmptyLocked()
		e.mu.Unlock()
		if done {
			return
		}
	}
}

type fastAttempt struct {
	edges     *FastEdges
	run       string
	committed bool
}

func (e *FastEdges) attempt(ctx context.Context, store *db.CoreStore, run string, fast, runtime bool) *fastAttempt {
	e.mu.Lock()
	out := e.attemptLocked(run, fast, runtime)
	e.mu.Unlock()
	if out.full {
		e.sweepFinished(ctx, store)
		e.mu.Lock()
		out = e.attemptLocked(run, fast, runtime)
		warn := out.full && e.shouldWarnFullLocked(time.Now())
		e.mu.Unlock()
		if warn {
			slog.Warn("fast follow edge table is full of active runs; child fast settings are not synchronized for new runs", "limit", e.limit, "run", run)
		}
	}
	if out.startSweeper {
		go func() {
			defer gosafe.Recover("live.FastEdges.attempt")
			e.runSweeper(context.WithoutCancel(ctx), store)
		}()
	}
	if !out.follow {
		return nil
	}
	return &fastAttempt{edges: e, run: run}
}

func (a *fastAttempt) finish() {
	if a == nil || a.committed {
		return
	}
	a.edges.mu.Lock()
	defer a.edges.mu.Unlock()
	if edge, ok := a.edges.m[a.run]; ok && !edge.warned {
		edge.warned = true
		slog.Warn("child fast settings were not synchronized; this edge will not be replayed; check the UI before the next start", "run", a.run)
	}
}

func (e *FastEdges) observeRuntime(run string, runtime, matchesScreen bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.observeRuntimeLocked(run, runtime, matchesScreen)
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func optEq(p *string, s string) bool {
	if p == nil {
		return s == ""
	}
	return *p == s
}

func optStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func fetchRun(ctx context.Context, store *db.CoreStore, runID string) (*db.Run, error) {
	var run *db.Run
	err := store.Read(func(q db.CoreConn) error {
		r, err := db.Fetch[db.Run](ctx, q, runID)
		run = r
		return err
	})
	return run, err
}

func fetchBot(ctx context.Context, store *db.CoreStore, botID string) (*db.Bot, error) {
	var bot *db.Bot
	err := store.Read(func(q db.CoreConn) error {
		b, err := db.Fetch[db.Bot](ctx, q, botID)
		bot = b
		return err
	})
	return bot, err
}

func (r *Runtime) CorrectRuntimeFromScreen(ctx context.Context, runID, screen string) bool {
	seen, ok := ParseStatusLine(screen)
	if !ok || r.store == nil {
		return false
	}
	run, err := fetchRun(ctx, r.store, runID)
	if err != nil || run == nil {
		return false
	}
	var prevEffort string
	if run.RuntimeEffort != nil {
		prevEffort = *run.RuntimeEffort
	}
	effort := EffectiveEffort(seen, prevEffort)
	if run.RuntimeFast != nil {
		r.edges.observeRuntime(runID, *run.RuntimeFast != 0, *run.RuntimeFast == boolInt(seen.Fast))
	}
	sameModel := run.RuntimeModel != nil && *run.RuntimeModel == seen.Model
	sameEffort := optEq(run.RuntimeEffort, effort)
	sameFast := run.RuntimeFast != nil && *run.RuntimeFast == boolInt(seen.Fast)
	if sameModel && sameEffort && sameFast {
		return false
	}
	bot, err := fetchBot(ctx, r.store, run.BotID)
	if err != nil || bot == nil {
		return false
	}
	fastEdge := bot.ManagedBy == "child" && run.RuntimeFast != nil && (*run.RuntimeFast != 0) != seen.Fast
	var attempt *fastAttempt
	if fastEdge {
		prevFast := run.RuntimeFast != nil && *run.RuntimeFast != 0
		attempt = r.edges.attempt(ctx, r.store, runID, seen.Fast, prevFast)
	}
	defer attempt.finish()

	model := ""
	if !sameModel {
		model = seen.Model
	}
	action, effortValue := EffortFollowFor(seen.Effort, prevEffort)
	clearEffort := action == EffortClear
	if action != EffortSet {
		effortValue = ""
	}
	fastWrite := attempt != nil
	changed := false
	applied := bot.ManagedBy != "child" && screenShowsPendingSettings(*bot, *run, seen)
	err = r.store.Write(ctx, func(q db.CoreConn) error {
		if bot.ManagedBy == "child" && (model != "" || effortValue != "" || clearEffort || fastWrite) {
			var fastArg any
			if fastWrite {
				fastArg = boolInt(seen.Fast)
			}
			res, err := q.ExecContext(ctx,
				`UPDATE bots SET model=COALESCE(?, model), effort=CASE WHEN ? THEN NULL ELSE COALESCE(?, effort) END, fast=COALESCE(?, fast)
				 WHERE id=? AND managed_by='child'
				   AND (COALESCE(?, model) IS NOT model OR (CASE WHEN ? THEN NULL ELSE COALESCE(?, effort) END) IS NOT effort OR COALESCE(?, fast) IS NOT fast)`,
				optStr(model), clearEffort, optStr(effortValue), fastArg, bot.ID,
				optStr(model), clearEffort, optStr(effortValue), fastArg)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			changed = n > 0
		}
		if r.before != nil {
			if err := r.before(ctx, runID); err != nil {
				return err
			}
		}
		res, err := q.ExecContext(ctx, "UPDATE runs SET runtime_model = ?, runtime_effort = ?, runtime_fast = ? WHERE id = ?",
			seen.Model, optStr(effort), boolInt(seen.Fast), runID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errRuntimeNotWritten
		}
		if applied {
			_, err = q.ExecContext(ctx, "UPDATE runs SET launch_rev = ?, live_rev = NULL WHERE id = ?", launchrev.Of(*bot), runID)
		}
		return err
	})
	if err != nil {
		slog.Debug("codex runtime correction did not commit", "run", runID, "error", err)
		return false
	}
	r.edges.observeRuntime(runID, seen.Fast, true)
	if attempt != nil {
		attempt.committed = true
	}
	if (changed || applied) && r.emit != nil {
		r.emit.BotChanged(ctx, run.BotID)
	}
	if r.emit != nil {
		r.emit.BotStatus(ctx, run.BotID)
	}
	slog.Info("codex runtime corrected from the status line", "run", runID, "model", seen.Model, "effort", effort, "fast", seen.Fast)
	return true
}

func (r *Runtime) HintMovesRuntime(ctx context.Context, runID, screen string) bool {
	seen, ok := ParseStatusLine(screen)
	if !ok {
		return false
	}
	run, err := fetchRun(ctx, r.store, runID)
	if err != nil || run == nil {
		return true
	}
	var prev string
	if run.RuntimeEffort != nil {
		prev = *run.RuntimeEffort
	}
	return run.RuntimeModel == nil || *run.RuntimeModel != seen.Model ||
		!optEq(run.RuntimeEffort, EffectiveEffort(seen, prev)) ||
		run.RuntimeFast == nil || *run.RuntimeFast != boolInt(seen.Fast)
}

type footerContextWindow struct {
	UsedPercentage float64 `json:"used_percentage"`
}

const footerWarningsKey = "codex_warnings"

func (r *Runtime) RecordFooterFromScreen(ctx context.Context, runID, screen string) bool {
	footer, ok := codexstatus.ParseFooter(screen)
	warnings, composerSeen := codexstatus.WarningCount(screen)
	if (!ok && !composerSeen) || r.store == nil {
		return false
	}
	run, err := fetchRun(ctx, r.store, runID)
	if err != nil || run == nil {
		return false
	}
	line := run.StatusLine
	if ok {
		line = &footer.Line
	}
	if next, err := footerStatus(run.StatusJSON, footer, ok, warnings, composerSeen); err != nil || sameOptString(run.StatusLine, line) && sameOptString(run.StatusJSON, next) {
		return false
	}
	err = r.store.Write(ctx, func(q db.CoreConn) error {
		held, err := db.Fetch[db.Run](ctx, q, runID)
		if err != nil || held == nil {
			return err
		}
		next, err := footerStatus(held.StatusJSON, footer, ok, warnings, composerSeen)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "UPDATE runs SET status_line = ?, status_json = ? WHERE id = ?", line, next, runID)
		return err
	})
	if err != nil {
		return false
	}
	if r.emit != nil {
		r.emit.BotStatus(ctx, run.BotID)
	}
	return true
}

func footerStatus(previous *string, footer codexstatus.Footer, hasFooter bool, warnings int, composerSeen bool) (*string, error) {
	status := map[string]any{}
	if previous != nil {
		var held map[string]json.RawMessage
		if json.Unmarshal([]byte(*previous), &held) == nil {
			for k, v := range held {
				status[k] = v
			}
		}
	}
	if hasFooter {
		for _, key := range resumecontext.ContextKeys() {
			delete(status, key)
		}
		if footer.ContextUsedPct != nil {
			status["context_window"] = footerContextWindow{UsedPercentage: *footer.ContextUsedPct}
		}
	}
	if composerSeen {
		delete(status, footerWarningsKey)
		if warnings > 0 {
			status[footerWarningsKey] = warnings
		}
	}
	if len(status) == 0 {
		return nil, nil
	}
	raw, err := serdejson.MarshalString(status)
	if err != nil {
		return nil, err
	}
	return &raw, nil
}

func sameOptString(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
