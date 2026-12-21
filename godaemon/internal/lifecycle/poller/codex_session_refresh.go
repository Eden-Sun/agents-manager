package poller

import (
	"context"
	"log/slog"
	"strconv"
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

	sqlInFlightTurn = "SELECT id FROM turns WHERE run_id = ? AND status = 'in_flight'"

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

type idleBind struct {
	key    string
	seen   string
	logged string
	delay  time.Duration
	next   ports.MonoTime
}

type CodexIdleBinds struct {
	mu   sync.Mutex
	runs map[string]*idleBind
}

func NewCodexIdleBinds() *CodexIdleBinds {
	return &CodexIdleBinds{runs: map[string]*idleBind{}}
}

func (b *CodexIdleBinds) due(run, key string, now ports.MonoTime) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.runs[run]
	if e != nil && e.key == key && now < e.next {
		return false
	}
	if e == nil {
		if len(b.runs) > codexIdleBindKeep {
			for id, old := range b.runs {
				if time.Duration(now-old.next) >= CodexIdleBindMax {
					delete(b.runs, id)
				}
			}
		}
		e = &idleBind{}
		b.runs[run] = e
	}
	if e.key != key {
		e.key, e.seen, e.delay = key, "", 0
	}
	e.next = now + ports.MonoTime(max(e.delay, CodexIdleBindEvery))
	return true
}

func (b *CodexIdleBinds) missed(run string, now ports.MonoTime, reason, seen string) (changed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.runs[run]
	if e == nil {
		return false
	}
	paneChanged := seen != "" && e.seen != "" && seen != e.seen
	if seen != "" {
		e.seen = seen
	}
	if paneChanged || e.delay == 0 {
		e.delay = CodexIdleBindEvery
	} else {
		e.delay = min(2*e.delay, CodexIdleBindMax)
	}
	e.next = now + ports.MonoTime(e.delay)
	changed = e.logged != reason
	e.logged = reason
	return changed
}

func (b *CodexIdleBinds) forget(run string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.runs, run)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func idleBindKey(ctx context.Context, store *db.CoreStore, run db.Run) string {
	var turn string
	if err := store.Read(func(q db.CoreConn) error {
		_, err := scanOne(ctx, q, sqlInFlightTurn, []any{run.ID}, &turn)
		return err
	}); err != nil {
		slog.Warn("codex idle bind could not read the run's turn", "run", run.ID, "error", err)
	}
	var generation string
	if run.HostGeneration != nil {
		generation = strconv.FormatInt(*run.HostGeneration, 10)
	}
	return strings.Join([]string{deref(run.PaneID), deref(run.HerdrSession), deref(run.TerminalID), deref(run.Host), generation,
		run.AgentStatus, deref(run.AgentStatusSince), turn}, "|")
}

func idleBindSeen(a ports.HerdrAgentInfo) string {
	var session string
	if a.AgentSession != nil {
		session = a.AgentSession.Value
	}
	return strings.Join([]string{a.Kind, a.Status, a.PaneID, deref(a.TerminalID), session}, "|")
}

func (b *CodexIdleBinds) Refresh(ctx context.Context, store *db.CoreStore, clock ports.Clock, h CodexRefreshHost, run db.Run) (db.Run, bool) {
	if run.NativeSessionID != nil || (run.State != "starting" && run.State != "running") || !b.due(run.ID, idleBindKey(ctx, store, run), clock.MonoNow()) {
		return run, false
	}
	var seen string
	fresh, err := refreshCodexSession(ctx, store, clock, h, run, nil, func(a ports.HerdrAgentInfo) { seen = idleBindSeen(a) })
	if err == nil && fresh != nil {
		b.forget(run.ID)
		slog.Info("codex native session idle bind", "run", run.ID, "reason", "bound")
		return *fresh, true
	}
	reason := "not_proven"
	if err != nil {
		reason = "read_or_write_failed"
	}
	if b.missed(run.ID, clock.MonoNow(), reason, seen) {
		slog.Info("codex native session idle bind", "run", run.ID, "reason", reason)
	}
	return run, false
}

func refreshCodexSession(ctx context.Context, store *db.CoreStore, clock ports.Clock, h CodexRefreshHost, run db.Run, turn *string, observed func(ports.HerdrAgentInfo)) (*db.Run, error) {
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
	if observed != nil {
		observed(*seen)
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
