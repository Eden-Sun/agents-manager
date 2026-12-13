package runtime

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type RecoveryError string

func (e RecoveryError) Error() string { return string(e) }

const (
	ErrRecoveryBounds     RecoveryError = "api_startup_bounds"
	ErrRecoveryNotStartup RecoveryError = "api_startup_not_exclusive"
	ErrRecoveryStorage    RecoveryError = "api_startup_storage"
	ErrRecoveryUnresolved RecoveryError = "api_startup_unresolved"
)

func RecoveryCode(err error) string {
	var e RecoveryError
	if errors.As(err, &e) {
		return string(e)
	}
	return string(ErrRecoveryStorage)
}

type StartupCheckpoint int

const (
	CheckpointSafe StartupCheckpoint = iota + 1
	CheckpointFenced
	CheckpointUnresolved
)

type StartupRestore int

const (
	RestoreRestored StartupRestore = iota + 1
	RestoreAlreadyCurrent
	RestoreFenced
	RestoreUnresolved
)

type RecoveryCounts struct {
	Scanned, Applied, AlreadyApplied, Restored, AlreadyCurrent, Unresolved, Fenced int
}

type RecoveryPage struct {
	Counts RecoveryCounts
	Next   *core.StartupCursor
}

type Recovery struct {
	Runtime      *Runtime
	Store        *db.CoreStore
	StartupReady func() bool
	Hooks        RecoveryHooks
}

type RecoveryHooks struct {
	BeforeCursorCAS func(botID string)
}

func (rc *Recovery) guard(ctx context.Context, id core.AdapterIdentity) (*StartupGuard, error) {
	return rc.Runtime.StartupGuard(ctx, rc.StartupReady, id)
}

func (rc *Recovery) guardMatches(id core.AdapterIdentity, g *StartupGuard) bool {
	return rc.Runtime.StartupGuardMatches(rc.StartupReady(), id, g)
}

func noteUnresolved(item core.Pending, why string) {
	slog.Warn("API bot startup recovery: receipt unresolved", "bot", item.Identity.BotID, "run", item.Identity.RunID, "turn", item.Identity.TurnID, "generation", item.Identity.Generation, "revision", item.Revision, "why", why)
}

var errRollback = errors.New("rollback")

func (rc *Recovery) inRollbackTx(ctx context.Context, fn func(q db.CoreConn) error) error {
	err := rc.Store.Write(ctx, func(q db.CoreConn) error {
		if err := fn(q); err != nil {
			return err
		}
		return errRollback
	})
	if errors.Is(err, errRollback) {
		return nil
	}
	return err
}

func startupCheckpointOn(ctx context.Context, q db.CoreConn, id core.AdapterIdentity, revision int64) (StartupCheckpoint, error) {
	inFlight, err := core.OwnerOn(ctx, q, id, revision, "in_flight")
	if err != nil {
		return 0, ErrRecoveryStorage
	}
	completed, err := core.OwnerOn(ctx, q, id, revision, "completed")
	if err != nil {
		return 0, ErrRecoveryStorage
	}
	ownerFailed, err := core.OwnerOn(ctx, q, id, revision, "failed")
	if err != nil {
		return 0, ErrRecoveryStorage
	}
	if !(inFlight || completed || ownerFailed) {
		return CheckpointFenced, nil
	}
	rows, err := q.QueryContext(ctx, "SELECT format_version,CASE WHEN length(CAST(checkpoint_json AS BLOB))<=? THEN checkpoint_json ELSE NULL END FROM api_bot_sessions WHERE id=? AND bot_id=? AND owner_run_id=? AND owner_turn_id=? AND generation=? AND revision=?",
		db.MaxCheckpointBytes, id.SessionID, id.BotID, id.RunID, id.TurnID, id.Generation, revision)
	if err != nil {
		return 0, ErrRecoveryStorage
	}
	var version int64
	var raw *string
	found := rows.Next()
	if found {
		err = rows.Scan(db.StrictDests(&version, &raw)...)
	} else {
		err = rows.Err()
	}
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, ErrRecoveryStorage
	}
	if !found || version != 1 || raw == nil {
		return CheckpointUnresolved, nil
	}
	if checkpointSettled(*raw, ownerFailed) {
		return CheckpointSafe, nil
	}
	return CheckpointUnresolved, nil
}

func checkpointSettled(raw string, ownerFailed bool) bool {
	value, err := serdejson.DecodeAny(raw)
	if err != nil {
		return false
	}
	cp, err := db.NewCheckpoint(value)
	if err != nil {
		return false
	}
	state, err := runner.DecodeState(cp.Value())
	if err != nil {
		return false
	}
	if id := state.ProviderID(); id != anthropic.ID && id != openai.ID {
		return false
	}
	return StartupContextSettled(&state, ownerFailed)
}

func StartupContextSettled(state *core.State, ownerFailed bool) bool {
	if !db.PendingSettledAfterFailedOwner(state.APIPending, state.ToolPending != nil, ownerFailed) {
		return false
	}
	if state.ProviderID() == openai.ID {
		unpaired, err := openai.OpenAiCodec{}.UnpairedToolCalls(state)
		if err != nil || len(unpaired) != 0 {
			return false
		}
		for _, r := range state.Responses {
			items := r.Content
			for _, item := range items {
				m, _ := item.(map[string]any)
				if t, _ := m["type"].(string); t != "function_call" {
					continue
				}
				callID, ok := m["call_id"].(string)
				if !ok {
					return false
				}
				if _, done := state.CompletedToolIDs[callID]; !done {
					return false
				}
			}
		}
		return true
	}
	declared := map[string]struct{}{}
	returned := map[string]struct{}{}
	for _, message := range state.Messages {
		blocks, ok := message.Content.([]any)
		if !ok {
			continue
		}
		for _, block := range blocks {
			m, _ := block.(map[string]any)
			kind, _ := m["type"].(string)
			switch {
			case message.Role == "assistant" && kind == "tool_use":
				id, ok := m["id"].(string)
				if !ok {
					return false
				}
				declared[id] = struct{}{}
			case message.Role == "user" && kind == "tool_result":
				id, ok := m["tool_use_id"].(string)
				if !ok {
					return false
				}
				if _, has := m["content"]; !has {
					return false
				}
				returned[id] = struct{}{}
			}
		}
	}
	inResponses := map[string]struct{}{}
	for _, r := range state.Responses {
		calls, err := r.Tools()
		if err != nil {
			return false
		}
		for _, c := range calls {
			inResponses[c.ID] = struct{}{}
		}
	}
	for id := range declared {
		if _, ok := state.CompletedToolIDs[id]; !ok {
			return false
		}
		if _, ok := returned[id]; !ok {
			return false
		}
	}
	for id := range inResponses {
		if _, ok := state.CompletedToolIDs[id]; !ok {
			return false
		}
	}
	for id := range returned {
		_, d := declared[id]
		_, r := inResponses[id]
		if !d && !r {
			return false
		}
	}
	return true
}

func startupMessageMatchesOn(ctx context.Context, q db.CoreConn, id core.AdapterIdentity, proven *runner.Committed) (bool, error) {
	var count int64
	rows, err := q.QueryContext(ctx, "SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='assistant'", id.TurnID)
	if err != nil {
		return false, ErrRecoveryStorage
	}
	if rows.Next() {
		err = rows.Scan(db.StrictDests(&count)...)
	} else if err = rows.Err(); err == nil {
		err = errors.New("COUNT(*) returned no row")
	}
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return false, ErrRecoveryStorage
	}
	if proven.Message == nil {
		return count == 0, nil
	}
	if count != 1 {
		return false, nil
	}
	m := proven.Message
	ok, err := scalarOn(ctx, q, "SELECT EXISTS(SELECT 1 FROM messages WHERE id=? AND conversation_id=? AND turn_id=? AND role='assistant' AND content=? AND source='transcript' AND incomplete=0 AND rewound_at IS NULL)", m.ID, m.ConversationID, id.TurnID, m.Content)
	if err != nil {
		return false, ErrRecoveryStorage
	}
	return ok, nil
}

func (rc *Recovery) CheckpointStatus(ctx context.Context, id core.AdapterIdentity, revision int64, g *StartupGuard) (StartupCheckpoint, error) {
	if !rc.guardMatches(id, g) {
		return CheckpointFenced, nil
	}
	result := CheckpointUnresolved
	err := rc.Store.Read(func(q db.CoreConn) error {
		var err error
		result, err = startupCheckpointOn(ctx, q, id, revision)
		return err
	})
	if err != nil {
		return 0, ErrRecoveryStorage
	}
	return result, nil
}

func (rc *Recovery) RestoreCursor(ctx context.Context, id core.AdapterIdentity, revision int64, g *StartupGuard) (StartupRestore, error) {
	if !rc.guardMatches(id, g) {
		return RestoreFenced, nil
	}
	var expected *SessionCursor
	if cur, ok := rc.Runtime.SessionCursorOf(id.BotID); ok {
		c := cur
		expected = &c
	}
	if expected != nil && (expected.Identity != id || expected.Revision != revision) {
		return RestoreFenced, nil
	}
	stored, err := core.Load(ctx, rc.Store, id)
	if err != nil {
		return 0, ErrRecoveryStorage
	}
	if stored == nil {
		return RestoreUnresolved, nil
	}
	if stored.Item.Revision != revision {
		return RestoreFenced, nil
	}
	if stored.State != core.ReceiptApplied {
		return RestoreUnresolved, nil
	}
	probe, err := runner.ProbeAfterJoin(ctx, rc.Store, id, stored.Item.Payload)
	if err != nil {
		return 0, ErrRecoveryStorage
	}
	switch probe.Kind {
	case runner.ProbeApplied:
	case runner.ProbeStale:
		return RestoreFenced, nil
	case runner.ProbePending, runner.ProbeUnconfirmed:
		return RestoreUnresolved, nil
	default:
		return RestoreUnresolved, nil
	}
	result := RestoreUnresolved
	installed, already := false, false
	err = rc.inRollbackTx(ctx, func(q db.CoreConn) error {
		safety, err := startupCheckpointOn(ctx, q, id, revision)
		if err != nil {
			return err
		}
		if safety != CheckpointSafe {
			result = RestoreUnresolved
			if safety == CheckpointFenced {
				result = RestoreFenced
			}
			return nil
		}
		status := "failed"
		if stored.Item.Payload.Outcome() == core.JoinCompleted {
			status = "completed"
		}
		exact, err := core.MatchesOn(ctx, q, stored.Item, core.ReceiptApplied)
		if err != nil {
			return ErrRecoveryStorage
		}
		valid := exact
		if valid {
			if valid, err = core.OwnerOn(ctx, q, id, revision, status); err != nil {
				return ErrRecoveryStorage
			}
		}
		if valid {
			if valid, err = startupMessageMatchesOn(ctx, q, id, probe.Committed); err != nil {
				return err
			}
		}
		if !valid {
			result = RestoreFenced
			return nil
		}
		if rc.Hooks.BeforeCursorCAS != nil {
			rc.Hooks.BeforeCursorCAS(id.BotID)
		}
		if !rc.guardMatches(id, g) {
			result = RestoreFenced
			return nil
		}
		installed, already = rc.Runtime.InstallStartupCursor(expected, id, revision)
		result = RestoreFenced
		if installed {
			result = RestoreRestored
			if already {
				result = RestoreAlreadyCurrent
			}
		}
		return nil
	})
	if err != nil {
		if installed && !already {
			rc.Runtime.UninstallStartupCursor(id, revision)
		}
		return 0, ErrRecoveryStorage
	}
	return result, nil
}

func (rc *Recovery) confirmApplied(ctx context.Context, item core.Pending, counts *RecoveryCounts) (bool, error) {
	probe, err := runner.ProbeAfterJoin(ctx, rc.Store, item.Identity, item.Payload)
	if err != nil {
		return false, ErrRecoveryStorage
	}
	switch probe.Kind {
	case runner.ProbeApplied:
		counts.AlreadyApplied++
		return true, nil
	case runner.ProbeStale:
		if core.FenceStale(ctx, rc.Store, item) != nil {
			return false, ErrRecoveryStorage
		}
		counts.Fenced++
		return false, nil
	case runner.ProbePending, runner.ProbeUnconfirmed:
	}
	counts.Unresolved++
	return false, nil
}

func (rc *Recovery) RecoverPage(ctx context.Context, after *core.StartupCursor, limit int, restore bool) (RecoveryPage, error) {
	if rc.StartupReady() {
		return RecoveryPage{}, ErrRecoveryNotStartup
	}
	page, err := core.StartupPageOf(ctx, rc.Store, after, limit)
	if err != nil {
		if errors.Is(err, core.ErrReceiptBounds) {
			return RecoveryPage{}, ErrRecoveryBounds
		}
		return RecoveryPage{}, ErrRecoveryStorage
	}
	var counts RecoveryCounts
	for _, stored := range page.Rows {
		counts.Scanned++
		item := stored.Item
		guard, err := rc.guard(ctx, item.Identity)
		if err != nil {
			switch {
			case errors.Is(err, StartupBusy):
				counts.Unresolved++
				noteUnresolved(item, "startup_guard_busy")
				continue
			case errors.Is(err, StartupNotStartup):
				return RecoveryPage{}, ErrRecoveryNotStartup
			}
			return RecoveryPage{}, ErrRecoveryStorage
		}
		err = rc.processOne(ctx, stored, guard, restore, &counts)
		guard.Release()
		if err != nil {
			return RecoveryPage{}, err
		}
	}
	return RecoveryPage{Counts: counts, Next: page.Next}, nil
}

func (rc *Recovery) processOne(ctx context.Context, stored core.Stored, guard *StartupGuard, restore bool, counts *RecoveryCounts) error {
	item := stored.Item
	if !restore && stored.State == core.ReceiptApplied {
		class, err := rc.classify(ctx, item)
		if err != nil {
			return err
		}
		switch class {
		case HistorySkip:
			return nil
		case HistoryUnresolved:
			counts.Unresolved++
			noteUnresolved(item, "applied_history_unresolved")
			return nil
		case HistoryLive:
		}
	}
	status, err := rc.CheckpointStatus(ctx, item.Identity, item.Revision, guard)
	if err != nil {
		return ErrRecoveryStorage
	}
	switch status {
	case CheckpointUnresolved:
		counts.Unresolved++
		noteUnresolved(item, "checkpoint_not_settled")
		return nil
	case CheckpointFenced:
		if !restore {
			counts.Unresolved++
			noteUnresolved(item, "checkpoint_fenced")
			return nil
		}
		if stored.State == core.ReceiptPending {
			if core.FenceStale(ctx, rc.Store, item) != nil {
				return ErrRecoveryStorage
			}
		}
		counts.Fenced++
		return nil
	case CheckpointSafe:
	}
	key := runner.TurnKey{BotID: item.Identity.BotID, RunID: item.Identity.RunID, TurnID: item.Identity.TurnID}
	confirmed := false
	switch stored.State {
	case core.ReceiptPending:
		out, err := runner.ConsumeReceipt(ctx, rc.Store, key, item)
		switch {
		case err == nil && out.Committed != nil:
			counts.Applied++
			confirmed = true
		case err == nil:
			counts.Fenced++
		case errors.Is(err, runner.ErrRetryable):
			return ErrRecoveryStorage
		case errors.Is(err, runner.ErrAmbiguous):
			if confirmed, err = rc.confirmApplied(ctx, item, counts); err != nil {
				return err
			}
		default:
			return ErrRecoveryStorage
		}
	case core.ReceiptApplied:
		if confirmed, err = rc.confirmApplied(ctx, item, counts); err != nil {
			return err
		}
	case core.ReceiptFenced:
		counts.Fenced++
	}
	if !confirmed || !restore {
		return nil
	}
	restored, err := rc.RestoreCursor(ctx, item.Identity, item.Revision, guard)
	if err != nil {
		return ErrRecoveryStorage
	}
	switch restored {
	case RestoreRestored:
		counts.Restored++
	case RestoreAlreadyCurrent:
		counts.AlreadyCurrent++
	case RestoreFenced:
		counts.Fenced++
	case RestoreUnresolved:
		counts.Unresolved++
	}
	return nil
}

func (rc *Recovery) RecoverAll(ctx context.Context) error {
	if rc.StartupReady() {
		return ErrRecoveryNotStartup
	}
	var after *core.StartupCursor
	for {
		page, err := rc.RecoverPage(ctx, after, 64, false)
		if err != nil {
			return err
		}
		if page.Counts.Unresolved != 0 || page.Counts.Fenced != 0 {
			return ErrRecoveryUnresolved
		}
		after = page.Next
		if after == nil {
			break
		}
	}
	return rc.AbandonAll(ctx)
}

func (rc *Recovery) Prune(ctx context.Context) string {
	out, err := db.APIBotPruneUnlessUnresolved(ctx, rc.Store)
	switch {
	case err != nil:
		return "api_startup_retention_storage"
	case out.Blocked:
		return "api_startup_retention_unresolved"
	}
	return ""
}

func (rc *Recovery) AbandonAll(ctx context.Context) error {
	type pair struct{ bot, run string }
	var after *pair
	for {
		var runs []pair
		err := rc.Store.Read(func(q db.CoreConn) error {
			var a1, a2, a3 any
			if after != nil {
				a1, a2, a3 = after.bot, after.bot, after.run
			}
			rows, err := q.QueryContext(ctx, "SELECT b.id,r.id FROM runs r JOIN bots b ON b.id=r.bot_id WHERE b.kind IN "+kinds.APISQLList+" AND r.state IN ('starting','running','stopping') AND (? IS NULL OR (b.id,r.id)>(?,?)) ORDER BY b.id,r.id LIMIT 64", a1, a2, a3)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var p pair
				if err := rows.Scan(db.StrictDests(&p.bot, &p.run)...); err != nil {
					return err
				}
				runs = append(runs, p)
			}
			return rows.Err()
		})
		if err != nil {
			return ErrRecoveryStorage
		}
		if len(runs) == 0 {
			break
		}
		last := runs[len(runs)-1]
		after = &last
		for _, p := range runs {
			if err := rc.abandonRun(ctx, p.bot, p.run); err != nil {
				return err
			}
		}
	}
	var remains bool
	err := rc.Store.Read(func(q db.CoreConn) error {
		var err error
		remains, err = scalarOn(ctx, q, "SELECT EXISTS(SELECT 1 FROM runs r JOIN bots b ON b.id=r.bot_id WHERE b.kind IN "+kinds.APISQLList+" AND r.state IN ('starting','running','stopping'))")
		return err
	})
	if err != nil {
		return ErrRecoveryStorage
	}
	if remains {
		return ErrRecoveryUnresolved
	}
	return nil
}

func (rc *Recovery) abandonRun(ctx context.Context, bot, run string) error {
	guard, err := rc.guard(ctx, core.AdapterIdentity{BotID: bot, RunID: run})
	if err != nil {
		switch {
		case errors.Is(err, StartupBusy):
			return ErrRecoveryUnresolved
		case errors.Is(err, StartupNotStartup):
			return ErrRecoveryNotStartup
		}
		return ErrRecoveryStorage
	}
	defer guard.Release()
	unresolved := false
	err = rc.Store.Write(ctx, func(q db.CoreConn) error {
		valid, err := scalarOn(ctx, q, "SELECT EXISTS(SELECT 1 FROM runs r JOIN bots b ON b.id=r.bot_id WHERE b.id=? AND b.kind IN "+kinds.APISQLList+" AND r.id=? AND r.state IN ('starting','running','stopping') AND NOT EXISTS(SELECT 1 FROM runs x WHERE x.bot_id=b.id AND x.id!=r.id AND x.state IN ('starting','running','stopping'))) AND NOT EXISTS(SELECT 1 FROM api_bot_join_receipts WHERE bot_id=? AND run_id=? AND state='pending') AND NOT EXISTS(SELECT 1 FROM turns t LEFT JOIN conversations c ON c.id=t.conversation_id WHERE t.run_id=? AND t.status IN ('in_flight','queued') AND (c.bot_id IS NOT ? OR EXISTS(SELECT 1 FROM messages m WHERE m.turn_id=t.id AND m.role='assistant')))",
			bot, run, bot, run, run, bot)
		if err != nil {
			return err
		}
		if !valid {
			slog.Warn("API bot startup recovery: run unresolved", "bot", bot, "run", run, "why", "run_not_abandonable")
			unresolved = true
			return errRollback
		}
		now := db.Now()
		if _, err := db.AbandonRunReservedOn(ctx, q, bot, run, now); err != nil {
			return err
		}
		if _, err := turnctl.AbandonAPIRunTurnsOn(ctx, q, bot, run); err != nil {
			return err
		}
		left, err := scalarOn(ctx, q, "SELECT EXISTS(SELECT 1 FROM turns WHERE run_id=? AND status IN ('in_flight','queued')) OR EXISTS(SELECT 1 FROM api_bot_attempts WHERE bot_id=? AND run_id=? AND state='reserved')", run, bot, run)
		if err != nil {
			return err
		}
		if left {
			slog.Warn("API bot startup recovery: run unresolved", "bot", bot, "run", run, "why", "turn_or_reserved_attempt_unsettled")
			unresolved = true
			return errRollback
		}
		res, err := q.ExecContext(ctx, "UPDATE runs SET state='exited', ended_at=COALESCE(ended_at,?), exit_reason='api_restart_abandoned' WHERE id=? AND bot_id=? AND state IN ('starting','running','stopping')", now, run, bot)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			unresolved = true
			return errRollback
		}
		return nil
	})
	if unresolved {
		return ErrRecoveryUnresolved
	}
	if err != nil {
		return ErrRecoveryStorage
	}
	return nil
}

type RecoverySteps struct {
	Recovery *Recovery
	Bots     func(ctx context.Context) (bool, error)
	Shutdown func() bool
}

func (s RecoverySteps) StartupReady() bool { return s.Recovery.StartupReady() }

func (s RecoverySteps) ShuttingDown() bool { return s.Shutdown() }

func (s RecoverySteps) HasAPIBots(ctx context.Context) (bool, error) { return s.Bots(ctx) }

func (s RecoverySteps) RecoverAll(ctx context.Context) string {
	if err := s.Recovery.RecoverAll(ctx); err != nil {
		return RecoveryCode(err)
	}
	return ""
}

func (s RecoverySteps) Prune(ctx context.Context) string { return s.Recovery.Prune(ctx) }
