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

type codexIdleRunInfo struct {
	state       string
	agentStatus string
	paneID      string
	agentName   string
}

func runInfoOf(run db.Run) codexIdleRunInfo {
	var pane, name string
	if run.PaneID != nil {
		pane = *run.PaneID
	}
	if run.AgentName != nil {
		name = *run.AgentName
	}
	return codexIdleRunInfo{
		state:       run.State,
		agentStatus: run.AgentStatus,
		paneID:      pane,
		agentName:   name,
	}
}

type codexIdleAgentInfo struct {
	set        bool
	name       string
	kind       string
	paneID     string
	status     string
	terminalID string
	session    string
}

func agentInfoOf(a *ports.HerdrAgentInfo) codexIdleAgentInfo {
	if a == nil {
		return codexIdleAgentInfo{}
	}
	var term, sess string
	if a.TerminalID != nil {
		term = *a.TerminalID
	}
	if id, ok := HerdrSessionID(*a); ok {
		sess = id
	}
	return codexIdleAgentInfo{
		set:        true,
		name:       a.Name,
		kind:       a.Kind,
		paneID:     a.PaneID,
		status:     a.Status,
		terminalID: term,
		session:    sess,
	}
}

type codexIdleEntry struct {
	next       ports.MonoTime
	delay      time.Duration
	lastReason string
	hasRun     bool
	runInfo    codexIdleRunInfo
	hasStatus  bool
	status     string
	agentInfo  codexIdleAgentInfo
}

type CodexIdleBinds struct {
	mu      sync.Mutex
	entries map[string]*codexIdleEntry
}

func NewCodexIdleBinds() *CodexIdleBinds {
	return &CodexIdleBinds{entries: map[string]*codexIdleEntry{}}
}

func (b *CodexIdleBinds) Reset(run string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[run]; e != nil {
		e.delay = 0
		e.next = 0
	}
}

func (b *CodexIdleBinds) ObserveStatus(run, status string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[run]
	if e == nil {
		return
	}
	if e.hasStatus && e.status == status {
		return
	}
	e.hasStatus = true
	e.status = status
	e.delay = 0
	e.next = 0
}

func (b *CodexIdleBinds) RetainRuns(active []ports.RunID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.entries) == 0 {
		return
	}
	keep := make(map[string]struct{}, len(active))
	for _, id := range active {
		keep[string(id)] = struct{}{}
	}
	for id := range b.entries {
		if _, ok := keep[id]; !ok {
			delete(b.entries, id)
		}
	}
}

func (b *CodexIdleBinds) due(run string, now ports.MonoTime) bool {
	return b.claim(run, nil, now)
}

func (b *CodexIdleBinds) claim(run string, info *codexIdleRunInfo, now ports.MonoTime) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[run]
	if e != nil && info != nil && e.hasRun && e.runInfo != *info {
		e.delay = 0
		e.next = 0
	}
	if e != nil && e.delay > 0 && now < e.next {
		return false
	}
	if len(b.entries) > codexIdleBindKeep {
		for id, cur := range b.entries {
			if id != run && (cur.delay == 0 || now >= cur.next) {
				delete(b.entries, id)
			}
		}
	}
	if e == nil {
		e = &codexIdleEntry{}
		b.entries[run] = e
	}
	delay := CodexIdleBindEvery
	if e.delay > 0 {
		delay = min(e.delay*2, CodexIdleBindMax)
	}
	e.delay = delay
	e.next = now + ports.MonoTime(delay)
	if info != nil {
		e.hasRun = true
		e.runInfo = *info
		e.hasStatus = true
		e.status = info.agentStatus
	}
	return true
}

func (b *CodexIdleBinds) finish(run string, now ports.MonoTime, reason string, seen *ports.HerdrAgentInfo) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[run]
	if reason == "bound" {
		shouldLog := e == nil || e.lastReason != reason
		delete(b.entries, run)
		return shouldLog
	}
	if e == nil {
		return true
	}
	shouldLog := e.lastReason != reason
	e.lastReason = reason
	seenInfo := agentInfoOf(seen)
	if seenInfo.set {
		if e.agentInfo.set && e.agentInfo != seenInfo && e.delay > 0 {
			e.delay = CodexIdleBindEvery
			e.next = now + ports.MonoTime(CodexIdleBindEvery)
		}
		e.agentInfo = seenInfo
	}
	return shouldLog
}

func (b *CodexIdleBinds) Refresh(ctx context.Context, store *db.CoreStore, clock ports.Clock, h CodexRefreshHost, run db.Run) (db.Run, bool) {
	if run.NativeSessionID != nil || (run.State != "starting" && run.State != "running") {
		return run, false
	}
	now := clock.MonoNow()
	info := runInfoOf(run)
	if !b.claim(run.ID, &info, now) {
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
	if b.finish(run.ID, now, reason, seen) {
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
