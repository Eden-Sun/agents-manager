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
	CodexIdleBindMax       = 10 * time.Minute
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

type codexIdleBind struct {
	next  ports.MonoTime
	delay time.Duration
	state string
}

type CodexIdleBinds struct {
	mu   sync.Mutex
	runs map[string]*codexIdleBind
}

func NewCodexIdleBinds() *CodexIdleBinds {
	return &CodexIdleBinds{runs: map[string]*codexIdleBind{}}
}

func (b *CodexIdleBinds) due(run string, now ports.MonoTime) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.runs[run]
	if ok && now < e.next {
		return false
	}
	if !ok {
		if len(b.runs) >= codexIdleBindKeep {
			for id, old := range b.runs {
				if time.Duration(now-old.next) >= CodexIdleBindMax {
					delete(b.runs, id)
				}
			}
		}
		e = &codexIdleBind{}
		b.runs[run] = e
	}
	e.next = now + ports.MonoTime(max(e.delay, CodexIdleBindEvery))
	return true
}

func (b *CodexIdleBinds) settle(run string, now ports.MonoTime, state string) (changed bool, delay time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.runs[run]
	if !ok {
		e = &codexIdleBind{}
		b.runs[run] = e
	}
	changed = e.state != state
	if changed || e.delay == 0 {
		e.delay = CodexIdleBindEvery
	} else {
		e.delay = min(2*e.delay, CodexIdleBindMax)
	}
	e.state, e.next = state, now+ports.MonoTime(e.delay)
	return changed, e.delay
}

func (b *CodexIdleBinds) TurnStarted(run string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if e, ok := b.runs[run]; ok {
		e.next, e.delay = 0, 0
	}
}

func (b *CodexIdleBinds) forget(run string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.runs, run)
}

func codexIdleState(reason string, run db.Run, seen *ports.HerdrAgentInfo) string {
	str := func(p *string) string {
		if p == nil {
			return "-"
		}
		return *p
	}
	parts := []string{reason, str(run.PaneID), str(run.HerdrSession), str(run.TerminalID)}
	if seen != nil {
		session := "-"
		if s := seen.AgentSession; s != nil {
			session = str(s.Kind) + ":" + s.Value
		}
		parts = append(parts, seen.Kind, seen.PaneID, str(seen.TerminalID), seen.Status, session)
	}
	return strings.Join(parts, "|")
}

func (b *CodexIdleBinds) Refresh(ctx context.Context, store *db.CoreStore, clock ports.Clock, h CodexRefreshHost, run db.Run) (db.Run, bool) {
	if run.NativeSessionID != nil || (run.State != "starting" && run.State != "running") || !b.due(run.ID, clock.MonoNow()) {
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
	if fresh != nil {
		b.forget(run.ID)
		slog.Info("codex native session idle bind", "run", run.ID, "reason", reason)
		return *fresh, true
	}
	if changed, delay := b.settle(run.ID, clock.MonoNow(), codexIdleState(reason, run, seen)); changed {
		slog.Info("codex native session idle bind", "run", run.ID, "reason", reason, "agent_status", agentStatus(seen), "retry_in", delay)
	}
	return run, false
}

func agentStatus(seen *ports.HerdrAgentInfo) string {
	if seen == nil {
		return "unseen"
	}
	return seen.Status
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
