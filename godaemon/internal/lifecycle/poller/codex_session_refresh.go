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

type codexRunSig struct {
	pane       string
	session    string
	terminal   string
	agentName  string
	host       string
	generation int64
	hasGen     bool
}

func sigOfRun(run db.Run) codexRunSig {
	deref := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	var gen int64
	if run.HostGeneration != nil {
		gen = *run.HostGeneration
	}
	return codexRunSig{
		pane:       deref(run.PaneID),
		session:    deref(run.HerdrSession),
		terminal:   deref(run.TerminalID),
		agentName:  deref(run.AgentName),
		host:       deref(run.Host),
		generation: gen,
		hasGen:     run.HostGeneration != nil,
	}
}

type codexAgentSig struct {
	name        string
	kind        string
	paneID      string
	workspaceID string
	tabID       string
	status      string
	cwd         string
	title       string
	terminalID  string
	hasTerminal bool
	sessionKind string
	hasSessKind bool
	sessionVal  string
	hasSession  bool
}

func sigOfAgent(a *ports.HerdrAgentInfo) (codexAgentSig, bool) {
	if a == nil {
		return codexAgentSig{}, false
	}
	deref := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	sig := codexAgentSig{
		name:        a.Name,
		kind:        a.Kind,
		paneID:      a.PaneID,
		workspaceID: a.WorkspaceID,
		tabID:       a.TabID,
		status:      a.Status,
		cwd:         deref(a.Cwd),
		title:       deref(a.TerminalTitleStripped),
		terminalID:  deref(a.TerminalID),
		hasTerminal: a.TerminalID != nil,
	}
	if a.AgentSession != nil {
		sig.hasSession = true
		sig.sessionVal = a.AgentSession.Value
		sig.hasSessKind = a.AgentSession.Kind != nil
		sig.sessionKind = deref(a.AgentSession.Kind)
	}
	return sig, true
}

func CodexIdleBackoff(misses uint32) time.Duration {
	if misses <= 1 {
		return CodexIdleBindEvery
	}
	shift := min(misses-1, 6)
	return min(CodexIdleBindEvery<<shift, CodexIdleBindMax)
}

type codexIdleEntry struct {
	last     ports.MonoTime
	hasLast  bool
	misses   uint32
	reason   string
	runSig   codexRunSig
	agentSig codexAgentSig
	hasAgent bool
}

type CodexIdleBinds struct {
	mu      sync.Mutex
	entries map[string]codexIdleEntry
}

func NewCodexIdleBinds() *CodexIdleBinds {
	return &CodexIdleBinds{entries: map[string]codexIdleEntry{}}
}

func (b *CodexIdleBinds) Reset(runID string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	if e, ok := b.entries[runID]; ok {
		e.hasLast = false
		e.misses = 0
		b.entries[runID] = e
	}
	b.mu.Unlock()
}

func (b *CodexIdleBinds) Forget(runID string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	delete(b.entries, runID)
	b.mu.Unlock()
}

func (b *CodexIdleBinds) RetainRuns(active []string) {
	if b == nil {
		return
	}
	keep := make(map[string]struct{}, len(active))
	for _, id := range active {
		keep[id] = struct{}{}
	}
	b.mu.Lock()
	for id := range b.entries {
		if _, ok := keep[id]; !ok {
			delete(b.entries, id)
		}
	}
	b.mu.Unlock()
}

func (b *CodexIdleBinds) claim(run db.Run, now ports.MonoTime) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	sig := sigOfRun(run)
	e, ok := b.entries[run.ID]
	if ok && e.runSig != sig {
		e.hasLast = false
		e.misses = 0
		e.hasAgent = false
	}
	if ok && e.hasLast && time.Duration(now-e.last) < CodexIdleBackoff(e.misses) {
		return false
	}
	if len(b.entries) > codexIdleBindKeep {
		for id, cur := range b.entries {
			if id != run.ID && (!cur.hasLast || time.Duration(now-cur.last) >= CodexIdleBackoff(cur.misses)) {
				delete(b.entries, id)
			}
		}
	}
	e.runSig = sig
	e.last = now
	e.hasLast = true
	b.entries[run.ID] = e
	return true
}

func (b *CodexIdleBinds) finish(run db.Run, now ports.MonoTime, seen *ports.HerdrAgentInfo, reason string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if reason == "bound" {
		delete(b.entries, run.ID)
		return true
	}
	e := b.entries[run.ID]
	e.runSig = sigOfRun(run)
	e.last = now
	e.hasLast = true
	agentSig, hasAgent := sigOfAgent(seen)
	agentChanged := e.hasAgent && hasAgent && e.agentSig != agentSig
	if hasAgent {
		e.agentSig = agentSig
		e.hasAgent = true
	}
	if agentChanged {
		e.misses = 1
	} else if e.misses < ^uint32(0) {
		e.misses++
	}
	shouldLog := e.reason != reason
	e.reason = reason
	b.entries[run.ID] = e
	return shouldLog
}

func (b *CodexIdleBinds) Refresh(ctx context.Context, store *db.CoreStore, clock ports.Clock, h CodexRefreshHost, run db.Run) (db.Run, bool) {
	now := clock.MonoNow()
	if run.NativeSessionID != nil || (run.State != "starting" && run.State != "running") || !b.claim(run, now) {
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
	if b.finish(run, clock.MonoNow(), seen, reason) {
		slog.Info("codex native session idle bind", "run", run.ID, "reason", reason)
	}
	if err != nil || fresh == nil {
		return run, false
	}
	return *fresh, true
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
