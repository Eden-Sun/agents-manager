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
	codexIdleBindKeep      = 512
	codexIdleBindMax       = 10 * time.Minute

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
	fresh, err := refreshCodexSession(ctx, store, clock, h, run, &t, nil)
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

type CodexIdleBinds struct {
	mu   sync.Mutex
	last map[string]*idleBind
}

func NewCodexIdleBinds() *CodexIdleBinds {
	return &CodexIdleBinds{last: map[string]*idleBind{}}
}

type idleBind struct {
	at     ports.MonoTime
	delay  time.Duration
	reason string
	agent  *idleAgent
	busy   bool
}

type idleAgent struct {
	name, kind, pane, status, terminal, session string
}

func (b *CodexIdleBinds) Reset(run string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if state := b.last[run]; state != nil {
		state.delay = 0
	}
}

func (b *CodexIdleBinds) Observe(run string, a ports.HerdrAgentInfo) {
	terminal, _ := filled(a.TerminalID)
	session, _ := HerdrSessionID(a)
	info := idleAgent{a.Name, a.Kind, a.PaneID, a.Status, terminal, session}
	b.mu.Lock()
	defer b.mu.Unlock()
	if state := b.last[run]; state != nil {
		if state.agent != nil && *state.agent != info {
			state.delay = 0
		}
		state.agent = &info
	}
}

func (b *CodexIdleBinds) begin(run string, now ports.MonoTime) *idleBind {
	b.mu.Lock()
	defer b.mu.Unlock()
	state := b.last[run]
	if state != nil && (state.busy || time.Duration(now-state.at) < state.delay) {
		return nil
	}
	if len(b.last) > codexIdleBindKeep {
		for id, old := range b.last {
			if !old.busy && time.Duration(now-old.at) > 2*codexIdleBindMax {
				delete(b.last, id)
			}
		}
	}
	if state == nil {
		state = &idleBind{}
	}
	state.at, state.busy = now, true
	b.last[run] = state
	return state
}

func (b *CodexIdleBinds) Refresh(ctx context.Context, store *db.CoreStore, clock ports.Clock, h CodexRefreshHost, run db.Run) (db.Run, bool) {
	if run.NativeSessionID != nil || (run.State != "starting" && run.State != "running") {
		return run, false
	}
	state := b.begin(run.ID, clock.MonoNow())
	if state == nil {
		return run, false
	}
	fresh, err := refreshCodexSession(ctx, store, clock, h, run, nil, b)
	reason := "not_proven"
	switch {
	case err != nil:
		reason = "read_or_write_failed"
	case fresh != nil:
		reason = "bound"
	}
	b.mu.Lock()
	state.busy = false
	state.delay = min(max(CodexIdleBindEvery, 2*state.delay), codexIdleBindMax)
	changed := state.reason != reason
	state.reason = reason
	b.mu.Unlock()
	if changed {
		slog.Info("codex native session idle bind", "run", run.ID, "reason", reason)
	}
	if err != nil || fresh == nil {
		return run, false
	}
	return *fresh, true
}

func refreshCodexSession(ctx context.Context, store *db.CoreStore, clock ports.Clock, h CodexRefreshHost, run db.Run, turn *string, idle *CodexIdleBinds) (*db.Run, error) {
	pane, okPane := filled(run.PaneID)
	session, okSession := filled(run.HerdrSession)
	terminal, okTerminal := filled(run.TerminalID)
	if !okPane || !okSession || !okTerminal {
		return nil, nil
	}
	var host *string
	var generation *int64
	if err := store.Read(func(q db.CoreConn) error {
		_, err := scanOne(ctx, q, sqlRunHost, []any{run.ID}, &host, &generation)
		return err
	}); err != nil {
		return nil, err
	}
	client, err := h.CodexClient(ctx, run)
	if err != nil {
		return nil, nil
	}
	fence := client.Fence()
	epoch, hasEpoch := h.TargetEpoch(fence)
	if (host != nil && *host != fence.HostID) || !sameEpoch(generation, epoch, hasEpoch) {
		return nil, nil
	}
	started := clock.MonoNow()
	octx, cancel := context.WithTimeout(ctx, codexObservationBudget)
	seen, err := client.AgentGet(octx, pane)
	cancel()
	if err != nil || seen == nil {
		return nil, nil
	}
	if idle != nil {
		idle.Observe(run.ID, *seen)
	}
	if seen.PaneID != pane || seen.Kind != "codex" || seen.TerminalID == nil || *seen.TerminalID != terminal {
		return nil, nil
	}
	native, ok := HerdrSessionID(*seen)
	if !ok {
		return nil, nil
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
		return nil, err
	}
	if !ran || fresh == nil {
		return nil, nil
	}
	if fresh.ResumeSessionID != nil {
		if err := h.ConsumeResume(ctx, *fresh, native); err != nil {
			slog.Warn("codex resume check after the session refresh failed", "run", run.ID, "error", err)
		}
	}
	return fresh, nil
}
