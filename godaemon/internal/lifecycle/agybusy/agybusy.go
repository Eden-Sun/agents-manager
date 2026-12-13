package agybusy

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	agystatusline "github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	ReportedAtKey = "agm_state_at"
	NotIdleReason = "agy stop with background work still running"
)

type LiveState struct {
	AgentState              string
	TaskCount               uint32
	PendingInputCount       uint32
	ToolConfirmationPending bool
	SubagentWaiting         bool
	ReportedAt              int64
	InsertedAt              int64
}

type Report struct {
	AgentState              string
	TaskCount               uint32
	PendingInputCount       uint32
	ToolConfirmationPending bool
	SubagentWaiting         bool
	ReportedAt              *time.Time
}

func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

func parseMillis(s string) (int64, bool) {
	t, ok := rstime.ParseRFC3339(s)
	if !ok {
		return 0, false
	}
	return t.Instant.UnixMilli(), true
}

func decodeObject(raw string) (map[string]any, bool) {
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

func FromStatusJSON(raw *string) (LiveState, bool) {
	if raw == nil {
		return LiveState{}, false
	}
	v, ok := decodeObject(*raw)
	if !ok {
		return LiveState{}, false
	}
	state, _ := v["agent_state"].(string)
	state = strings.TrimSpace(state)
	if state == "" {
		return LiveState{}, false
	}
	count := func(key string) uint32 {
		n, _ := v[key].(json.Number)
		u, err := strconv.ParseUint(string(n), 10, 64)
		if err != nil {
			return 0
		}
		return uint32(u)
	}
	pending, _ := v["tool_confirmation_pending"].(bool)
	reported := int64(0)
	if s, ok := v[ReportedAtKey].(string); ok {
		reported, _ = parseMillis(s)
	}
	return LiveState{
		AgentState:              lowerASCII(state),
		TaskCount:               count("task_count"),
		PendingInputCount:       count("pending_input_count"),
		ToolConfirmationPending: pending,
		SubagentWaiting:         agystatusline.HasWaitingSubagent(v["subagents"]),
		ReportedAt:              reported,
	}, true
}

func (s LiveState) IsWaitingForInput() bool {
	return s.AgentState == "idle" && !s.ToolConfirmationPending && !s.SubagentWaiting && s.PendingInputCount == 0 &&
		(s.InsertedAt == 0 || s.ReportedAt > s.InsertedAt)
}

func (s LiveState) IsBusy() bool {
	if s.TaskCount > 0 || s.ToolConfirmationPending || s.SubagentWaiting {
		return true
	}
	return slices.Contains([]string{"working", "tool_use", "reviewing", "initializing", "authenticating"}, s.AgentState)
}

func (s LiveState) IsFullyIdle() bool {
	return s.AgentState == "idle" && s.TaskCount == 0 && !s.ToolConfirmationPending && !s.SubagentWaiting
}

type evidence struct {
	turn ports.TurnID
	at   int64
}

type RunRetainer interface {
	RetainRuns(active []ports.RunID)
}

type Tracker struct {
	db    *db.CoreStore
	clock ports.Clock
	held  RunRetainer

	mu       sync.Mutex
	evidence map[ports.RunID]evidence
	live     map[ports.RunID]LiveState
}

func New(store *db.CoreStore, clock ports.Clock, held RunRetainer) *Tracker {
	return &Tracker{db: store, clock: clock, held: held, evidence: map[ports.RunID]evidence{}, live: map[ports.RunID]LiveState{}}
}

func (t *Tracker) nowMS() int64 { return t.clock.Now().UnixMilli() }

func (t *Tracker) reportedMS(at *time.Time) int64 {
	if at == nil {
		return t.nowMS()
	}
	return min(at.UnixMilli(), t.nowMS())
}

func (t *Tracker) noteEvidence(run ports.RunID, turn ports.TurnID, at int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s, ok := t.live[run]; ok && s.IsFullyIdle() && s.ReportedAt > at {
		return false
	}
	if e, ok := t.evidence[run]; ok && e.turn == turn {
		at = max(at, e.at)
	}
	t.evidence[run] = evidence{turn: turn, at: at}
	return true
}

func (t *Tracker) MarkNotIdle(run ports.RunID, turn ports.TurnID) {
	t.noteEvidence(run, turn, t.nowMS())
}

func (t *Tracker) evidenceOf(run ports.RunID) (evidence, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.evidence[run]
	return e, ok
}

func (t *Tracker) LiveState(run ports.RunID) (LiveState, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s, ok := t.live[run]
	return s, ok
}

func (t *Tracker) inFlight(ctx context.Context, run ports.RunID) (turn *db.Turn, err error) {
	err = t.db.Read(func(q db.CoreConn) error {
		turn, err = db.InFlightTurn(ctx, q, run)
		return err
	})
	return turn, err
}

func (t *Tracker) exec(ctx context.Context, query string, args ...any) error {
	return t.db.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, query, args...)
		return err
	})
}

func (t *Tracker) StopPredatesEvidence(ctx context.Context, run db.Run, receivedAt *string) (bool, error) {
	if receivedAt == nil {
		return false, nil
	}
	fired, ok := parseMillis(*receivedAt)
	if !ok {
		return false, nil
	}
	if err := t.Restore(ctx, run); err != nil {
		return false, err
	}
	turn, err := t.inFlight(ctx, run.ID)
	if err != nil || turn == nil {
		return false, err
	}
	e, ok := t.evidenceOf(run.ID)
	return ok && e.turn == turn.ID && fired < e.at, nil
}

func (t *Tracker) RecordNotIdle(ctx context.Context, run db.Run, turn ports.TurnID, at *time.Time) error {
	if err := t.Restore(ctx, run); err != nil {
		return err
	}
	ms := t.reportedMS(at)
	if !t.noteEvidence(run.ID, turn, ms) {
		return nil
	}
	return t.exec(ctx, "UPDATE turns SET agy_not_idle_at = MAX(COALESCE(agy_not_idle_at, 0), ?) WHERE id = ?", ms, turn)
}

func (t *Tracker) forgetStoredEvidence(ctx context.Context, run ports.RunID) error {
	return t.exec(ctx, "UPDATE turns SET agy_not_idle_at = NULL WHERE run_id = ? AND agy_not_idle_at IS NOT NULL", run)
}

func (t *Tracker) Clear(run ports.RunID) {
	now := t.nowMS()
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.evidence, run)
	t.live[run] = LiveState{ReportedAt: now}
}

func (t *Tracker) ClearStored(ctx context.Context, run ports.RunID) error {
	t.Clear(run)
	if err := t.forgetStoredEvidence(ctx, run); err != nil {
		return err
	}
	return t.exec(ctx, "UPDATE runs SET status_json = json_set(status_json, '$.agent_state', 'idle', '$.task_count', 0, '$.pending_input_count', 0,\n"+
		"                                                '$.tool_confirmation_pending', json('false'), '$.subagents', json('[]'))\n"+
		"          WHERE id = ? AND CASE WHEN json_valid(status_json) THEN json_extract(status_json, '$.agent_state') END IS NOT NULL", run)
}

func (t *Tracker) ClearForFailedTurn(ctx context.Context, turn ports.TurnID) error {
	var run string
	err := t.db.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT r.id FROM turns t JOIN runs r ON r.id = t.run_id JOIN bots b ON b.id = r.bot_id\n"+
			"          WHERE t.id = ? AND t.status = 'failed' AND b.kind = 'agy'", turn)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&run)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil || run == "" {
		return err
	}
	return t.ClearStored(ctx, run)
}

func storedEvidence(s LiveState, notIdleAt *int64) (int64, bool) {
	if notIdleAt == nil || (s.IsFullyIdle() && s.ReportedAt > *notIdleAt) {
		return 0, false
	}
	return *notIdleAt, true
}

func (t *Tracker) Restore(ctx context.Context, run db.Run) error {
	if _, ok := t.LiveState(run.ID); ok {
		return nil
	}
	var (
		turn      string
		notIdleAt *int64
		inserted  *string
	)
	err := t.db.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id, agy_not_idle_at FROM turns WHERE run_id = ? AND status = 'in_flight' ORDER BY created_at DESC, rowid DESC LIMIT 1", run.ID)
		if err != nil {
			return err
		}
		found := rows.Next()
		if found {
			err = rows.Scan(db.StrictDests(&turn, &notIdleAt)...)
		}
		if err == nil {
			err = rows.Err()
		}
		_ = rows.Close()
		if err != nil || !found {
			return err
		}
		steers, err := q.QueryContext(ctx, "SELECT MAX(at) FROM (SELECT created_at AS at FROM codex_steers WHERE bot_id = ? AND turn_id = ?\n"+
			"                                  UNION ALL SELECT created_at FROM messages WHERE turn_id = ? AND sent_via = 'supplement')", run.BotID, turn, turn)
		if err != nil {
			return err
		}
		defer steers.Close()
		if steers.Next() {
			if err := steers.Scan(db.StrictDests(&inserted)...); err != nil {
				return err
			}
		}
		return steers.Err()
	})
	if err != nil {
		return err
	}
	var state LiveState
	var at int64
	var held bool
	if turn != "" {
		state, _ = FromStatusJSON(run.StatusJSON)
		if inserted != nil {
			state.InsertedAt, _ = parseMillis(*inserted)
		}
		at, held = storedEvidence(state, notIdleAt)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if held {
		if _, ok := t.evidence[run.ID]; !ok {
			t.evidence[run.ID] = evidence{turn: turn, at: at}
		}
	}
	if _, ok := t.live[run.ID]; !ok {
		t.live[run.ID] = state
	}
	return nil
}

func (t *Tracker) StampReportedAt(run ports.RunID, rich string, prev *string, reportedAt *time.Time, refreshIdle bool) string {
	v, err := serdejson.DecodeAny(rich)
	if err != nil {
		return rich
	}
	at := t.reportedMS(reportedAt)
	old, hadOld := FromStatusJSON(prev)
	next, hasNext := FromStatusJSON(&rich)
	current, _ := t.LiveState(run)
	refresh := refreshIdle && hasNext && next.IsFullyIdle()
	if hadOld && old.ReportedAt > current.InsertedAt && !refresh && hasNext {
		next.ReportedAt = old.ReportedAt
		if age := at - old.ReportedAt; next == old && age >= 0 && age < 30_000 {
			at = old.ReportedAt
		}
	}
	if o, ok := v.(map[string]any); ok {
		o[ReportedAtKey] = rstime.Time{Instant: time.UnixMilli(at)}.ISOMillis()
	}
	out, err := serdejson.MarshalString(v)
	if err != nil {
		return rich
	}
	return out
}

func (t *Tracker) NoteInserted(run ports.RunID) {
	now := t.nowMS()
	t.mu.Lock()
	defer t.mu.Unlock()
	if s, ok := t.live[run]; ok {
		s.InsertedAt = now
		t.live[run] = s
	}
}

func (t *Tracker) WaitingOnBackground(run ports.RunID, turn ports.TurnID) (LiveState, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s, ok := t.live[run]
	e, has := t.evidence[run]
	if !ok || !s.IsWaitingForInput() || !(s.TaskCount > 0 || (has && e.turn == turn)) {
		return LiveState{}, false
	}
	return s, true
}

func (t *Tracker) NoteStatusline(run ports.RunID, r Report) bool {
	now := t.nowMS()
	state := LiveState{
		AgentState:              lowerASCII(strings.TrimSpace(r.AgentState)),
		TaskCount:               r.TaskCount,
		PendingInputCount:       r.PendingInputCount,
		ToolConfirmationPending: r.ToolConfirmationPending,
		SubagentWaiting:         r.SubagentWaiting,
		ReportedAt:              now,
	}
	if r.ReportedAt != nil {
		state.ReportedAt = min(r.ReportedAt.UnixMilli(), now)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	prev, had := t.live[run]
	if r.ReportedAt != nil && had && prev.AgentState != "" && prev.ReportedAt > state.ReportedAt {
		return false
	}
	state.InsertedAt = prev.InsertedAt
	t.live[run] = state
	if e, ok := t.evidence[run]; ok && state.IsFullyIdle() && state.ReportedAt > e.at {
		delete(t.evidence, run)
	}
	return true
}

func (t *Tracker) ApplyStatusline(ctx context.Context, run db.Run, r Report) (bool, error) {
	if err := t.Restore(ctx, run); err != nil {
		return false, err
	}
	_, had := t.evidenceOf(run.ID)
	if !t.NoteStatusline(run.ID, r) {
		return false, nil
	}
	if _, has := t.evidenceOf(run.ID); had && !has {
		if err := t.forgetStoredEvidence(ctx, run.ID); err != nil {
			return false, err
		}
	}
	if r.TaskCount == 0 {
		return true, nil
	}
	turn, err := t.inFlight(ctx, run.ID)
	if err != nil || turn == nil {
		return err == nil, err
	}
	if e, ok := t.evidenceOf(run.ID); !ok || e.turn != turn.ID {
		if err := t.RecordNotIdle(ctx, run, turn.ID, r.ReportedAt); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (t *Tracker) ToolConfirmationPending(run ports.RunID) bool {
	s, _ := t.LiveState(run)
	return s.ToolConfirmationPending || s.SubagentWaiting
}

func (t *Tracker) Holds(run ports.RunID, turn ports.TurnID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s, ok := t.live[run]; ok && s.IsBusy() {
		return true
	}
	e, ok := t.evidence[run]
	return ok && e.turn == turn
}

func (t *Tracker) IsHeldStored(ctx context.Context, run db.Run, turn ports.TurnID) (bool, error) {
	if t.Holds(run.ID, turn) {
		return true, nil
	}
	if _, ok := t.LiveState(run.ID); ok {
		return false, nil
	}
	var notIdleAt *int64
	found := false
	err := t.db.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT agy_not_idle_at FROM turns WHERE id = ? AND run_id = ? AND status = 'in_flight'", turn, run.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if found = rows.Next(); found {
			if err := rows.Scan(db.StrictDests(&notIdleAt)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil || !found {
		return false, err
	}
	state, _ := FromStatusJSON(run.StatusJSON)
	_, held := storedEvidence(state, notIdleAt)
	return state.IsBusy() || held, nil
}

func (t *Tracker) ShouldHold(ctx context.Context, run db.Run, turn ports.TurnID, screen string) bool {
	if err := t.Restore(ctx, run); err != nil {
		slog.Warn("agy busy evidence unreadable; leaving the turn in flight", "run", run.ID, "error", err)
		return true
	}
	return t.Holds(run.ID, turn) || agyscreen.IsBusy(screen) || tasksOnScreen(screen) > 0
}

func tasksOnScreen(screen string) uint32 {
	lines := composer.Lines(screen)
	for i, l := range lines {
		lines[i] = composer.StripANSI(l)
	}
	return lcaux.ParseBackgroundJobs("agy", strings.Join(lines, "\n"))
}

func (t *Tracker) RetainRuns(active []ports.RunID) {
	t.held.RetainRuns(active)
	t.mu.Lock()
	defer t.mu.Unlock()
	for id := range t.evidence {
		if !slices.Contains(active, id) {
			delete(t.evidence, id)
		}
	}
	for id := range t.live {
		if !slices.Contains(active, id) {
			delete(t.live, id)
		}
	}
}
