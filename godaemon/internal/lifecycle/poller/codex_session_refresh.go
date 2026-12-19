package poller

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	codexObservationBudget = 5 * time.Second
	CodexIdleBindEvery     = 30 * time.Second
	codexIdleBindMaxEvery  = 10 * time.Minute
	codexIdleBindKeep      = 512

	sqlRunHost          = "SELECT host, host_generation FROM runs WHERE id = ?"
	sqlLatestTurnForRun = "SELECT id FROM turns WHERE run_id = ? ORDER BY created_at DESC, id DESC LIMIT 1"

	sqlBindCodexSession = `UPDATE runs SET native_session_id=? WHERE id=? AND bot_id=? AND adopted=?
             AND state IN ('starting','running','stopping') AND ended_at IS NULL AND native_session_id IS NULL
             AND pane_id=? AND herdr_session=? AND terminal_id=? AND host IS ? AND host_generation IS ?
             AND EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id
                        WHERE b.id=runs.bot_id AND b.kind='codex' AND b.deleted_at IS NULL AND p.host=?)
             AND (? IS NULL OR EXISTS(SELECT 1 FROM turns t WHERE t.id=? AND t.run_id=runs.id AND t.status='in_flight' AND t.delivery='ok'))
             AND NOT EXISTS(SELECT 1 FROM runs other WHERE other.bot_id=runs.bot_id AND other.id<>runs.id
                            AND other.state IN ('starting','running','stopping') AND other.ended_at IS NULL)`
)

type CodexAgentClient interface {
	Fence() ports.HostFence
	AgentGet(ctx context.Context, pane string) (*ports.HerdrAgentInfo, error)
}

type CodexRefreshHost interface {
	CodexClient(ctx context.Context, run db.Run) (CodexAgentClient, error)
	TargetEpoch(fence ports.HostFence) (int64, bool)
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
	ConsumeResume(ctx context.Context, run db.Run, native string) error
}

func filled(s *string) (string, bool) {
	if s == nil || strings.TrimSpace(*s) == "" {
		return "", false
	}
	return *s, true
}

func sameEpoch(stored *int64, epoch int64, has bool) bool {
	if stored == nil || !has {
		return stored == nil && !has
	}
	return *stored == epoch
}

func HerdrSessionID(a ports.HerdrAgentInfo) (string, bool) {
	s := a.AgentSession
	if s == nil || (s.Kind != nil && *s.Kind != "id") {
		return "", false
	}
	id := strings.TrimSpace(s.Value)
	return id, id != ""
}

func RefreshCodexSession(ctx context.Context, store *db.CoreStore, clock ports.Clock, h CodexRefreshHost, run db.Run, bot db.Bot, turn ports.TurnID) (db.Run, bool) {
	if bot.Kind != "codex" || run.NativeSessionID != nil {
		return run, false
	}
	t := string(turn)
	fresh, _, err := refreshCodexSession(ctx, store, clock, h, run, &t)
	reason, basis := "not_proven", "not_proven"
	switch {
	case err != nil:
		reason = "read_or_write_failed"
	case fresh != nil:
		reason, basis = "bound", "same_host_session_pane_terminal"
	}
	slog.Info("codex native session refresh", "run", run.ID, "turn", turn, "adopted", run.Adopted, "reason", reason, "basis", basis)
	if err != nil || fresh == nil {
		return run, false
	}
	return *fresh, true
}

type codexIdleBindState struct {
	last     ports.MonoTime
	wait     time.Duration
	reason   string
	agent    string
	hasAgent bool
	status   string
	turn     string
	pending  bool
}

type CodexIdleBinds struct {
	mu     sync.Mutex
	states map[string]*codexIdleBindState
}

func NewCodexIdleBinds() *CodexIdleBinds {
	return &CodexIdleBinds{states: map[string]*codexIdleBindState{}}
}

func (b *CodexIdleBinds) forget(run string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.states, run)
}

func (b *CodexIdleBinds) begin(run string, now ports.MonoTime, status, turn string, hasTurn bool) (bool, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	st, ok := b.states[run]
	if !ok {
		if len(b.states) > codexIdleBindKeep {
			oldest, oldestAt := "", ports.MonoTime(0)
			for id, other := range b.states {
				if oldest == "" || other.last < oldestAt {
					oldest, oldestAt = id, other.last
				}
			}
			delete(b.states, oldest)
		}
		b.states[run] = &codexIdleBindState{last: now, status: status, turn: turn, pending: true}
		return true, false
	}
	reset := false
	if st.status != status || (hasTurn && st.turn != turn) {
		reset = true
		st.wait = 0
		st.reason = ""
		st.status = status
		if hasTurn {
			st.turn = turn
		}
	}
	if st.pending && time.Duration(now-st.last) < CodexIdleBindEvery {
		return false, reset
	}
	wait := st.wait
	if wait == 0 {
		wait = CodexIdleBindEvery
	}
	if !reset && time.Duration(now-st.last) < wait {
		return false, reset
	}
	st.last = now
	st.pending = true
	return true, reset
}

func (b *CodexIdleBinds) record(run, reason, agent string, seen bool) (bool, time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	st, ok := b.states[run]
	if !ok {
		st = &codexIdleBindState{}
		b.states[run] = st
	}
	st.pending = false
	if reason == "bound" {
		delete(b.states, run)
		return true, 0
	}
	changed := seen && st.hasAgent && st.agent != agent
	if seen {
		st.agent = agent
		st.hasAgent = true
	}
	switch {
	case changed || st.wait == 0:
		st.wait = CodexIdleBindEvery
	case st.wait >= codexIdleBindMaxEvery:
		st.wait = codexIdleBindMaxEvery
	default:
		st.wait *= 2
		if st.wait > codexIdleBindMaxEvery {
			st.wait = codexIdleBindMaxEvery
		}
	}
	logged := st.reason == "" || st.reason != reason || changed
	if logged {
		st.reason = reason
	}
	return logged, st.wait
}

func (b *CodexIdleBinds) Refresh(ctx context.Context, store *db.CoreStore, clock ports.Clock, h CodexRefreshHost, run db.Run) (db.Run, bool) {
	if run.NativeSessionID != nil || (run.State != "starting" && run.State != "running") {
		b.forget(run.ID)
		return run, false
	}
	turn, hasTurn := latestTurnForRun(ctx, store, run.ID)
	due, _ := b.begin(run.ID, clock.MonoNow(), run.AgentStatus, turn, hasTurn)
	if !due {
		return run, false
	}
	fresh, seen, err := refreshCodexSession(ctx, store, clock, h, run, nil)
	reason := "not_proven"
	switch {
	case err != nil:
		reason = "read_or_write_failed"
	case fresh != nil:
		reason = "bound"
	}
	logged, wait := b.record(run.ID, reason, codexAgentFingerprint(seen), seen != nil)
	if logged {
		if reason == "bound" {
			slog.Info("codex native session idle bind", "run", run.ID, "reason", reason)
		} else {
			slog.Info("codex native session idle bind", "run", run.ID, "reason", reason, "retry_in", wait.String())
		}
	}
	if err != nil || fresh == nil {
		return run, false
	}
	return *fresh, true
}

func latestTurnForRun(ctx context.Context, store *db.CoreStore, runID string) (string, bool) {
	if store == nil {
		return "", false
	}
	var turn *string
	found := false
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		found, err = scanOne(ctx, q, sqlLatestTurnForRun, []any{runID}, &turn)
		return err
	}); err != nil || !found || turn == nil {
		return "", false
	}
	return *turn, true
}

func codexAgentFingerprint(a *ports.HerdrAgentInfo) string {
	if a == nil {
		return ""
	}
	terminal := ""
	if a.TerminalID != nil {
		terminal = *a.TerminalID
	}
	sessionKind, sessionValue := "", ""
	if a.AgentSession != nil {
		sessionValue = a.AgentSession.Value
		if a.AgentSession.Kind != nil {
			sessionKind = *a.AgentSession.Kind
		}
	}
	return strings.Join([]string{a.Kind, a.PaneID, a.WorkspaceID, a.TabID, a.Status, terminal, sessionKind, sessionValue}, "\x00")
}

func refreshCodexSession(ctx context.Context, store *db.CoreStore, clock ports.Clock, h CodexRefreshHost, run db.Run, turn *string) (*db.Run, *ports.HerdrAgentInfo, error) {
	pane, okPane := filled(run.PaneID)
	session, okSession := filled(run.HerdrSession)
	terminal, okTerminal := filled(run.TerminalID)
	if !okPane || !okSession || !okTerminal {
		return nil, nil, nil
	}
	var host *string
	var generation *int64
	if err := store.Read(func(q db.CoreConn) error {
		_, err := scanOne(ctx, q, sqlRunHost, []any{run.ID}, &host, &generation)
		return err
	}); err != nil {
		return nil, nil, err
	}
	client, err := h.CodexClient(ctx, run)
	if err != nil {
		return nil, nil, nil
	}
	fence := client.Fence()
	epoch, hasEpoch := h.TargetEpoch(fence)
	if (host != nil && *host != fence.HostID) || !sameEpoch(generation, epoch, hasEpoch) {
		return nil, nil, nil
	}
	started := clock.MonoNow()
	octx, cancel := context.WithTimeout(ctx, codexObservationBudget)
	seen, err := client.AgentGet(octx, pane)
	cancel()
	if err != nil || seen == nil {
		return nil, nil, nil
	}
	if seen.PaneID != pane || seen.Kind != "codex" || seen.TerminalID == nil || *seen.TerminalID != terminal {
		return nil, seen, nil
	}
	native, ok := HerdrSessionID(*seen)
	if !ok {
		return nil, seen, nil
	}
	var fresh *db.Run
	ran, err := h.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		if clock.Since(started) >= codexObservationBudget {
			return nil
		}
		var changed int64
		if err := store.Write(ctx, func(q db.CoreConn) error {
			res, err := q.ExecContext(ctx, sqlBindCodexSession, native, run.ID, run.BotID, run.Adopted,
				pane, session, terminal, host, generation, fence.HostID, turn, turn)
			if err != nil {
				return err
			}
			changed, err = res.RowsAffected()
			return err
		}); err != nil || changed != 1 {
			return err
		}
		return store.Read(func(q db.CoreConn) (err error) {
			fresh, err = db.Fetch[db.Run](ctx, q, run.ID)
			return err
		})
	})
	if err != nil {
		return nil, seen, err
	}
	if !ran || fresh == nil {
		return nil, seen, nil
	}
	if fresh.ResumeSessionID != nil {
		if err := h.ConsumeResume(ctx, *fresh, native); err != nil {
			slog.Warn("codex resume check after the session refresh failed", "run", run.ID, "error", err)
		}
	}
	return fresh, seen, nil
}
