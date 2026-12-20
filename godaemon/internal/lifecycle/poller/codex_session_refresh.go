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
	codexIdleBindMax       = 10 * time.Minute
	codexIdleBindKeep      = 512

	sqlRunHost = "SELECT host, host_generation FROM runs WHERE id = ?"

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
	fresh, err := refreshCodexSession(ctx, store, clock, h, run, &t)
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
	next       ports.MonoTime
	interval   time.Duration
	runFP      string
	turn       string
	agentFP    string
	lastReason string
}

type CodexIdleBinds struct {
	mu     sync.Mutex
	states map[string]*codexIdleBindState
}

func NewCodexIdleBinds() *CodexIdleBinds {
	return &CodexIdleBinds{states: map[string]*codexIdleBindState{}}
}

func (b *CodexIdleBinds) Reset(run string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.states, run)
}

func codexIdleRunFingerprint(run db.Run) string {
	pane, _ := filled(run.PaneID)
	session, _ := filled(run.HerdrSession)
	return pane + "\x00" + session
}

func codexIdleAgentFingerprint(a *ports.HerdrAgentInfo) string {
	if a == nil {
		return ""
	}
	terminal, _ := filled(a.TerminalID)
	session, sessionKind := "", ""
	if a.AgentSession != nil {
		session = a.AgentSession.Value
		if a.AgentSession.Kind != nil {
			sessionKind = *a.AgentSession.Kind
		}
	}
	return strings.Join([]string{a.PaneID, a.Kind, a.Status, a.WorkspaceID, a.TabID, terminal, sessionKind, session}, "\x00")
}

func (b *CodexIdleBinds) acquire(run, runFP, turn string, now ports.MonoTime) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	st, ok := b.states[run]
	if ok && ((runFP != "" && st.runFP != "" && st.runFP != runFP) || (turn != "" && st.turn != turn)) {
		delete(b.states, run)
		ok = false
	}
	if !ok {
		if len(b.states) > codexIdleBindKeep {
			for id, s := range b.states {
				if now >= s.next {
					delete(b.states, id)
				}
			}
		}
		st = &codexIdleBindState{interval: CodexIdleBindEvery, runFP: runFP}
		b.states[run] = st
	}
	if runFP != "" {
		st.runFP = runFP
	}
	if turn != "" {
		st.turn = turn
	}
	if now < st.next {
		return false
	}
	st.next = now + ports.MonoTime(st.interval)
	return true
}

func (b *CodexIdleBinds) due(run string, now ports.MonoTime) bool {
	return b.acquire(run, "", "", now)
}

func (b *CodexIdleBinds) inFlightTurn(ctx context.Context, store *db.CoreStore, run string) string {
	var id string
	_ = store.Read(func(q db.CoreConn) error {
		turn, err := db.InFlightTurn(ctx, q, run)
		if err == nil && turn != nil {
			id = turn.ID
		}
		return nil
	})
	return id
}

func (b *CodexIdleBinds) Refresh(ctx context.Context, store *db.CoreStore, clock ports.Clock, h CodexRefreshHost, run db.Run) (db.Run, bool) {
	if run.NativeSessionID != nil || (run.State != "starting" && run.State != "running") {
		return run, false
	}
	turn := b.inFlightTurn(ctx, store, run.ID)
	if !b.acquire(run.ID, codexIdleRunFingerprint(run), turn, clock.MonoNow()) {
		return run, false
	}
	fresh, agentFP, err := refreshCodexSessionObserved(ctx, store, clock, h, run, nil)
	reason := "not_proven"
	switch {
	case err != nil:
		reason = "read_or_write_failed"
	case fresh != nil:
		reason = "bound"
	}
	if reason == "bound" {
		b.mu.Lock()
		_, existed := b.states[run.ID]
		prev := ""
		if existed {
			prev = b.states[run.ID].lastReason
		}
		delete(b.states, run.ID)
		b.mu.Unlock()
		if !existed || prev != reason {
			slog.Info("codex native session idle bind", "run", run.ID, "reason", reason)
		}
	} else if b.completeMiss(run.ID, agentFP, reason, clock.MonoNow()) {
		slog.Info("codex native session idle bind", "run", run.ID, "reason", reason)
	}
	if err != nil || fresh == nil {
		return run, false
	}
	return *fresh, true
}

func (b *CodexIdleBinds) completeMiss(run, agentFP, reason string, now ports.MonoTime) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	st, ok := b.states[run]
	if !ok {
		st = &codexIdleBindState{interval: CodexIdleBindEvery}
		b.states[run] = st
	}
	changed := agentFP != "" && st.agentFP != "" && st.agentFP != agentFP
	if agentFP != "" {
		st.agentFP = agentFP
	}
	logIt := st.lastReason != reason
	st.lastReason = reason
	if changed {
		st.next = now + ports.MonoTime(CodexIdleBindEvery)
		st.interval = CodexIdleBindEvery * 2
		return logIt
	}
	st.interval *= 2
	if st.interval > codexIdleBindMax {
		st.interval = codexIdleBindMax
	}
	return logIt
}

func refreshCodexSession(ctx context.Context, store *db.CoreStore, clock ports.Clock, h CodexRefreshHost, run db.Run, turn *string) (*db.Run, error) {
	fresh, _, err := refreshCodexSessionObserved(ctx, store, clock, h, run, turn)
	return fresh, err
}

func refreshCodexSessionObserved(ctx context.Context, store *db.CoreStore, clock ports.Clock, h CodexRefreshHost, run db.Run, turn *string) (*db.Run, string, error) {
	pane, okPane := filled(run.PaneID)
	session, okSession := filled(run.HerdrSession)
	terminal, okTerminal := filled(run.TerminalID)
	if !okPane || !okSession || !okTerminal {
		return nil, "", nil
	}
	var host *string
	var generation *int64
	if err := store.Read(func(q db.CoreConn) error {
		_, err := scanOne(ctx, q, sqlRunHost, []any{run.ID}, &host, &generation)
		return err
	}); err != nil {
		return nil, "", err
	}
	client, err := h.CodexClient(ctx, run)
	if err != nil {
		return nil, "", nil
	}
	fence := client.Fence()
	epoch, hasEpoch := h.TargetEpoch(fence)
	if (host != nil && *host != fence.HostID) || !sameEpoch(generation, epoch, hasEpoch) {
		return nil, "", nil
	}
	started := clock.MonoNow()
	octx, cancel := context.WithTimeout(ctx, codexObservationBudget)
	seen, err := client.AgentGet(octx, pane)
	cancel()
	if err != nil || seen == nil {
		return nil, "", nil
	}
	agentFP := codexIdleAgentFingerprint(seen)
	if seen.PaneID != pane || seen.Kind != "codex" || seen.TerminalID == nil || *seen.TerminalID != terminal {
		return nil, agentFP, nil
	}
	native, ok := HerdrSessionID(*seen)
	if !ok {
		return nil, agentFP, nil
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
		return nil, agentFP, err
	}
	if !ran || fresh == nil {
		return nil, agentFP, nil
	}
	if fresh.ResumeSessionID != nil {
		if err := h.ConsumeResume(ctx, *fresh, native); err != nil {
			slog.Warn("codex resume check after the session refresh failed", "run", run.ID, "error", err)
		}
	}
	return fresh, agentFP, nil
}
