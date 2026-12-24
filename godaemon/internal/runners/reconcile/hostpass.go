package reconcile

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	sqlLiveProjectIDs    = "SELECT id FROM projects WHERE deleted_at IS NULL ORDER BY position, created_at"
	sqlLiveBotIDsOnHost  = "SELECT b.id FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.host = ? ORDER BY b.created_at"
	sqlClearProjectWS    = "UPDATE projects SET workspace_id=NULL WHERE id=?"
	sqlNewestRunID       = "SELECT id FROM runs WHERE bot_id=? AND COALESCE(herdr_session, ?)=? ORDER BY rowid DESC LIMIT 1"
	sqlNewestTerminalRun = "SELECT id FROM runs WHERE bot_id=? AND terminal_id IS NOT NULL AND COALESCE(herdr_session, ?)=? ORDER BY rowid DESC LIMIT 1"
	sqlKeepRun           = "UPDATE runs SET pane_id=?, workspace_id=?, tab_id=?, agent_status=COALESCE(?, agent_status), agent_name=COALESCE(?, agent_name), herdr_session=COALESCE(herdr_session, ?), native_session_id=COALESCE(native_session_id, ?), terminal_id=COALESCE(?, terminal_id), state=CASE WHEN state='starting' OR (state='stopping' AND ?=0) THEN 'running' ELSE state END WHERE id=?"
	sqlClearSleep        = "DELETE FROM bot_sleeps WHERE bot_id = (SELECT bot_id FROM runs WHERE id = ? AND state = 'running')"
	sqlAdoptRun          = "INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, tab_id, adopted, agent_name, herdr_session, native_session_id, terminal_id, started_at, agent_status_since) VALUES (?,?,'running',?,?,?,?,1,?,?,?,?,?,?)"
	sqlBindProjectWS     = "UPDATE projects SET workspace_id=? WHERE id=? AND workspace_id IS NULL"
	sqlEndedRunCount     = "SELECT COUNT(*) FROM runs WHERE bot_id = ? AND state NOT IN ('starting','running','stopping')"
	sqlChildLatestRun    = "SELECT id FROM runs WHERE bot_id = ? AND COALESCE(herdr_session, ?)=? ORDER BY rowid DESC LIMIT 1"
	sqlLiveParentOnHost  = "SELECT b.id FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ? AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.host = ?"

	reasonAgentGone      = "agent not found during reconcile"
	whyParentReplaced    = "parent_replaced_child"
	whyAgentGone         = "reconcile_agent_gone"
	whyRunAlreadyEnded   = "reconcile_run_already_ended"
	statusWorking        = "working"
	managedChild         = "child"
	errSnapshotMissing   = "session.snapshot on host `%s` has no `%s`; skipping reconcile so nothing is cleared"
	errAgentListFailed   = "agent.list failed on host `%s`: %v; skipping reconcile so runs are not falsely exited"
	errUnknownHost       = "unknown host `%s`"
	panesKey, workspaces = "panes", "workspaces"
)

type PassHerdr interface {
	SessionSnapshot(ctx context.Context, fence ports.HostFence, session ports.SessionID) (json.RawMessage, error)
	AgentList(ctx context.Context, fence ports.HostFence, session ports.SessionID) ([]ports.HerdrAgentInfo, error)
	AgentGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, target string) (*ports.HerdrAgentInfo, error)
	AgentRename(ctx context.Context, fence ports.HostFence, session ports.SessionID, target, name string) (ports.HerdrAgentInfo, error)
	PaneGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (*ports.HerdrPaneInfo, error)
	PaneProcessInfo(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) ([]ports.HerdrProcessInfo, error)
	PaneRead(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error)
	PaneClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) error
	TabList(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID string) ([]ports.HerdrTabInfo, error)
	TabClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, tabID string) (bool, error)
}

type PassHosts interface {
	SessionForHost(ctx context.Context, host string) (string, bool)
	Fence(ctx context.Context, host, session string) (ports.HostFence, bool)
	Isolated() bool
}

type AgentCover interface {
	CoversAgent(a ports.HerdrAgentInfo) bool
}

type SharedOwned interface {
	AgentCover
	CoversPane(pane map[string]any) bool
}

type SpawnHintStore interface {
	PruneStale(ctx context.Context)
	PruneDeadClaims(ctx context.Context, host, session string, livePanes []string)
	ForHost(ctx context.Context, host, session string) (map[string]string, error)
	Consume(ctx context.Context, host, paneID string)
}

type PassRuns interface {
	HasOpenRestartForRun(ctx context.Context, host, botID, runID string) (bool, error)
	ClaudeWorkingReport(ctx context.Context, run db.Run) observed.Report
	MarkRunExited(ctx context.Context, runID, reason string) queue.RunExit
	SweepStuckTurns(ctx context.Context, host string)
}

type ChildRetirement interface {
	RetireChild(ctx context.Context, botID, why string) (unreadable bool, err error)
	RetirementBlock(ctx context.Context, botID string) (*string, error)
	HerdrMaintenanceActive(ctx context.Context) (bool, error)
}

type PaneWatch interface {
	WatchPane(ctx context.Context, host, session, paneID string)
	UnwatchPane(ctx context.Context, host, session, paneID string)
	ScheduleCodexNoticeCapture(botID, runID string)
	SpawnAdoptedCapture(runID, botID string)
}

type PaneSurvey interface {
	SpawnDetectGithubHost(host string)
	HandoffFootprint(ctx context.Context, host, session string) (AgentCover, error)
	Shared(ctx context.Context, host string) (SharedOwned, bool, error)
	ScanPanesSnapshot(ctx context.Context, host string, snapshot json.RawMessage) (complete bool, panes int, err error)
	GCPanes(ctx context.Context, host string) (int, error)
	NotifyUnownedAndOrphans(ctx context.Context, host string) error
}

type ChildModels interface {
	CorrectRuntimeFromScreen(ctx context.Context, runID, text string) bool
	SyncChildIdentity(ctx context.Context, host string, bot db.Bot, paneID string, pid *int64)
	ProbeDue(host, botID, paneID string) bool
	ResetProbe(host, botID, paneID string)
	ClaudeDefaultEffort(ctx context.Context, host string, identity *string, alias string) (string, error)
	InsertSystemMessage(ctx context.Context, conversationID, message string) error
}

type Deferrer interface {
	ScheduleDeferredPass(host string)
}

type BotStatus interface {
	EmitBotStatus(ctx context.Context, botID string)
}

type HostPassDeps struct {
	Store    *db.CoreStore
	Herdr    PassHerdr
	Hosts    PassHosts
	Hints    SpawnHintStore
	Runs     PassRuns
	Retire   ChildRetirement
	Watch    PaneWatch
	Survey   PaneSurvey
	Models   ChildModels
	Locks    ports.BotLock
	Events   Events
	Status   BotStatus
	Deferred Deferrer
}

type HostPass struct {
	deps       HostPassDeps
	unverified warnDedupe
	misses     statusMisses
	now        func() time.Time
}

func NewHostPass(deps HostPassDeps) (*HostPass, error) {
	if deps.Store == nil || deps.Herdr == nil || deps.Hosts == nil || deps.Hints == nil || deps.Runs == nil || deps.Retire == nil ||
		deps.Watch == nil || deps.Survey == nil || deps.Models == nil || deps.Locks == nil || deps.Events == nil || deps.Status == nil || deps.Deferred == nil {
		return nil, ErrNotReady
	}
	return &HostPass{deps: deps, now: time.Now}, nil
}

func (h *HostPass) ready() bool { return h != nil && h.deps.Store != nil }

func (h *HostPass) ReconcileLocked(ctx context.Context, host string) ([]Lost, error) {
	lost, err := h.ReconcileWithoutSweep(ctx, host)
	if err != nil {
		return nil, err
	}
	h.deps.Runs.SweepStuckTurns(ctx, host)
	return lost, nil
}

type passClient struct {
	h       PassHerdr
	fence   ports.HostFence
	session string
}

func (c passClient) agentList(ctx context.Context) ([]ports.HerdrAgentInfo, error) {
	return c.h.AgentList(ctx, c.fence, c.session)
}

func (c passClient) agentGet(ctx context.Context, pane string) (*ports.HerdrAgentInfo, error) {
	return c.h.AgentGet(ctx, c.fence, c.session, pane)
}

func (c passClient) paneGet(ctx context.Context, pane string) (*ports.HerdrPaneInfo, error) {
	return c.h.PaneGet(ctx, c.fence, c.session, pane)
}

func (c passClient) processes(ctx context.Context, pane string) ([]ports.HerdrProcessInfo, error) {
	return c.h.PaneProcessInfo(ctx, c.fence, c.session, pane)
}

func (c passClient) rename(ctx context.Context, pane, name string) (ports.HerdrAgentInfo, error) {
	return c.h.AgentRename(ctx, c.fence, c.session, pane, name)
}

type parent struct {
	agentName string
	tabID     *string
	bot       db.Bot
}

type hostSnapshot struct {
	raw            json.RawMessage
	panes          []map[string]any
	liveWS         []string
	livePanes      []string
	panesWithAgent []string
}

func parseSnapshot(host string, raw json.RawMessage) (hostSnapshot, error) {
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		return hostSnapshot{}, err
	}
	for _, key := range []string{panesKey, workspaces} {
		if _, ok := top[key]; !ok {
			return hostSnapshot{}, fmt.Errorf(errSnapshotMissing, host, key)
		}
	}
	if _, ok := top[panesKey].([]any); !ok && top[panesKey] != nil {
		return hostSnapshot{}, fmt.Errorf(errSnapshotMissing, host, panesKey)
	}
	s := hostSnapshot{raw: raw}
	if ws, ok := top[workspaces].([]any); ok {
		for _, w := range ws {
			if m, ok := w.(map[string]any); ok {
				if id, ok := m["workspace_id"].(string); ok {
					s.liveWS = append(s.liveWS, id)
				}
			}
		}
	}
	if ps, ok := top[panesKey].([]any); ok {
		for _, p := range ps {
			m, ok := p.(map[string]any)
			if !ok {
				continue
			}
			s.panes = append(s.panes, m)
			if ws, ok := m["workspace_id"].(string); ok && ws != "" && !slices.Contains(s.liveWS, ws) {
				s.liveWS = append(s.liveWS, ws)
			}
			id, hasID := m["pane_id"].(string)
			if hasID {
				s.livePanes = append(s.livePanes, id)
			}
			if g, ok := m["agent"]; ok && g != nil && hasID {
				s.panesWithAgent = append(s.panesWithAgent, id)
			}
		}
	}
	return s, nil
}

func (h *HostPass) read(fn func(q db.CoreConn) error) error { return h.deps.Store.Read(fn) }

func (h *HostPass) write(ctx context.Context, fn func(q db.CoreConn) error) error {
	return h.deps.Store.Write(ctx, fn)
}

func (h *HostPass) ids(ctx context.Context, stmt string, args ...any) ([]string, error) {
	var out []string
	err := h.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}

func (h *HostPass) runByQuery(ctx context.Context, stmt string, args ...any) (*db.Run, error) {
	ids, err := h.ids(ctx, stmt, args...)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	var run *db.Run
	err = h.read(func(q db.CoreConn) error {
		var err error
		run, err = db.Fetch[db.Run](ctx, q, ids[0])
		return err
	})
	return run, err
}

func (h *HostPass) activeRun(ctx context.Context, botID string) (*db.Run, error) {
	var run *db.Run
	err := h.read(func(q db.CoreConn) error {
		var err error
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	return run, err
}

func (h *HostPass) count(ctx context.Context, stmt string, args ...any) (int64, error) {
	var n int64
	err := h.read(func(q db.CoreConn) error {
		var err error
		n, err = scanCount(ctx, q, stmt, args...)
		return err
	})
	return n, err
}

func (h *HostPass) liveProjects(ctx context.Context, host string) ([]db.Project, error) {
	ids, err := h.ids(ctx, sqlLiveProjectIDs)
	if err != nil {
		return nil, err
	}
	var out []db.Project
	err = h.read(func(q db.CoreConn) error {
		for _, id := range ids {
			p, err := db.ProjectByID(ctx, q, id)
			if err != nil {
				return err
			}
			if p != nil && p.Host == host {
				out = append(out, *p)
			}
		}
		return nil
	})
	return out, err
}

func (h *HostPass) liveBots(ctx context.Context, host string) ([]db.Bot, error) {
	ids, err := h.ids(ctx, sqlLiveBotIDsOnHost, host)
	if err != nil {
		return nil, err
	}
	var out []db.Bot
	err = h.read(func(q db.CoreConn) error {
		for _, id := range ids {
			b, err := db.Fetch[db.Bot](ctx, q, id)
			if err != nil {
				return err
			}
			if b != nil {
				out = append(out, *b)
			}
		}
		return nil
	})
	return out, err
}

type passState struct {
	host, session string
	client        passClient
	agents        []ports.HerdrAgentInfo
	hints         map[string]string
	hintsErr      error
	claimed       map[string]struct{}
	parents       []parent
	lost          []Lost
}

func (s *passState) isClaimed(pane string) bool {
	_, ok := s.claimed[pane]
	return ok
}

func (h *HostPass) ReconcileWithoutSweep(ctx context.Context, host string) ([]Lost, error) {
	if !h.ready() {
		return nil, ErrNotReady
	}
	session, ok := h.deps.Hosts.SessionForHost(ctx, host)
	if !ok {
		return nil, fmt.Errorf(errUnknownHost, host)
	}
	fence, ok := h.deps.Hosts.Fence(ctx, host, session)
	if !ok {
		return nil, fmt.Errorf(errUnknownHost, host)
	}
	client := passClient{h: h.deps.Herdr, fence: fence, session: session}
	h.deps.Survey.SpawnDetectGithubHost(host)
	raw, err := h.deps.Herdr.SessionSnapshot(ctx, fence, session)
	if err != nil {
		return nil, err
	}
	snap, err := parseSnapshot(host, raw)
	if err != nil {
		return nil, err
	}
	agents, err := client.agentList(ctx)
	if err != nil {
		return nil, fmt.Errorf(errAgentListFailed, host, err)
	}
	projects, err := h.liveProjects(ctx, host)
	if err != nil {
		return nil, err
	}
	labels := map[string]string{}
	handedOff := map[string]bool{}
	for _, p := range projects {
		labels[p.ID] = p.Label
		if p.HandedOffTo != nil {
			handedOff[p.ID] = true
		}
	}
	footprint, err := h.deps.Survey.HandoffFootprint(ctx, host, session)
	if err != nil {
		return nil, err
	}
	for _, p := range projects {
		if p.HandedOffTo != nil || p.WorkspaceID == nil || slices.Contains(snap.liveWS, *p.WorkspaceID) {
			continue
		}
		if err := h.write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, sqlClearProjectWS, p.ID)
			return err
		}); err != nil {
			return nil, err
		}
		slog.Info("workspace disappeared; mapping cleared", "host", host, "project", p.Label)
	}
	bots, err := h.liveBots(ctx, host)
	if err != nil {
		return nil, err
	}
	h.deps.Hints.PruneStale(ctx)
	h.deps.Hints.PruneDeadClaims(ctx, host, session, snap.livePanes)
	hints, hintsErr := h.deps.Hints.ForHost(ctx, host, session)
	st := &passState{host: host, session: session, client: client, agents: agents, hints: hints, hintsErr: hintsErr, claimed: map[string]struct{}{}}
	for _, bot := range bots {
		if kinds.IsAPI(bot.Kind) || handedOff[bot.ProjectID] || (bot.HerdrSession != nil && *bot.HerdrSession != session) {
			continue
		}
		if err := h.reconcileBot(ctx, st, bot); err != nil {
			return nil, err
		}
	}
	if err := h.adoptStrangers(ctx, st, labels, footprint, snap); err != nil {
		return nil, err
	}
	return st.lost, nil
}

func (h *HostPass) terminalBootstrap(ctx context.Context, st *passState, botID string, run db.Run, agent ports.HerdrAgentInfo, child bool) bool {
	if child || !activeState(run.State) || !paneIs(run, agent.PaneID) {
		return false
	}
	if trimmedPtr(run.TerminalID) != "" {
		return false
	}
	seen := agent.PaneIdentity()
	if seen.TerminalID == "" {
		return false
	}
	if ours := runIdentity(run).NativeSessionID; ours != "" && seen.NativeSessionID != "" && ours != seen.NativeSessionID {
		return false
	}
	newest, err := h.runByQuery(ctx, sqlNewestTerminalRun, botID, st.session, st.session)
	if err != nil || newest == nil {
		return false
	}
	return trimmedPtr(newest.TerminalID) == seen.TerminalID
}

func (h *HostPass) latestRun(ctx context.Context, st *passState, botID string, active *db.Run) (*db.Run, error) {
	if active != nil {
		return active, nil
	}
	newest, err := h.runByQuery(ctx, sqlNewestRunID, botID, st.session, st.session)
	if err != nil || newest == nil {
		return newest, err
	}
	if newest.TerminalID == nil && newest.NativeSessionID == nil {
		withTerminal, err := h.runByQuery(ctx, sqlNewestTerminalRun, botID, st.session, st.session)
		if err != nil {
			return nil, err
		}
		if withTerminal != nil {
			return withTerminal, nil
		}
	}
	return newest, nil
}

func (h *HostPass) reconcileBot(ctx context.Context, st *passState, bot db.Bot) error {
	guard, err := h.deps.Locks.LockBot(ctx, bot.ID)
	if err != nil {
		return err
	}
	defer guard.Unlock()
	active, err := h.activeRun(ctx, bot.ID)
	if err != nil {
		return err
	}
	if active != nil && active.HerdrSession != nil && *active.HerdrSession != st.session {
		return nil
	}
	label, err := h.projectLabel(ctx, bot.ProjectID)
	if err != nil {
		return err
	}
	computed := agentName(label, bot.ID)
	preserveStopping := false
	if active != nil && active.State == "stopping" {
		if preserveStopping, err = h.deps.Runs.HasOpenRestartForRun(ctx, st.host, bot.ID, active.ID); err != nil {
			return err
		}
	}
	idx := len(st.parents)
	st.parents = append(st.parents, parent{agentName: computed, bot: bot})
	latest, err := h.latestRun(ctx, st, bot.ID, active)
	if err != nil {
		return err
	}
	if latest == nil {
		return nil
	}
	child := bot.ManagedBy == managedChild
	paneEmpty := latest.PaneID == nil || *latest.PaneID == ""
	missingIdentity := paneEmpty && (latest.State == "starting" || latest.NativeSessionID == nil || *latest.NativeSessionID == "")
	unmappedStart := missingIdentity && active != nil && active.State == "starting"
	if missingIdentity {
		if !unmappedStart || len(st.agents) != 0 {
			return nil
		}
		again, err := st.client.agentList(ctx)
		if err != nil || len(again) != 0 {
			return nil
		}
	}
	var matches []ports.HerdrAgentInfo
	for _, a := range st.agents {
		if matchesRun(*latest, a, child) {
			matches = append(matches, a)
		}
	}
	if len(matches) > 1 {
		for _, a := range matches {
			st.claimed[a.PaneID] = struct{}{}
		}
		return nil
	}
	var found *ports.HerdrAgentInfo
	var unclaimed []ports.HerdrAgentInfo
	for _, a := range st.agents {
		if !st.isClaimed(a.PaneID) && matchesRun(*latest, a, child) {
			unclaimed = append(unclaimed, a)
		}
	}
	if len(unclaimed) == 1 {
		found = &unclaimed[0]
	}
	target := ""
	if found != nil {
		target = found.PaneID
	} else if latest.PaneID != nil {
		target = *latest.PaneID
	}
	if target != "" {
		agent, err := st.client.agentGet(ctx, target)
		switch {
		case err != nil:
			if latest.PaneID != nil {
				st.claimed[*latest.PaneID] = struct{}{}
			}
			slog.Warn("reconcile: cannot verify pane identity; leaving run unchanged", "host", st.host, "bot", bot.ID, "error", err)
			return nil
		case agent == nil:
			found = nil
		case matchesRun(*latest, *agent, child) && !st.isClaimed(agent.PaneID):
			found = agent
		case h.terminalBootstrap(ctx, st, bot.ID, *latest, *agent, child) && !st.isClaimed(agent.PaneID):
			found = agent
		default:
			if h.unverified.first(latest.ID, h.now()) {
				slog.Warn("reconcile: keeping run without reconnecting an unverified pane", "host", st.host, "session", st.session,
					"bot", bot.ID, "run", latest.ID, "pane", agent.PaneID, "reason", "instance_identity_unverified")
			}
			st.claimed[agent.PaneID] = struct{}{}
			return nil
		}
	} else if !unmappedStart {
		return nil
	}
	if found != nil && (active == nil || !paneIs(*active, found.PaneID)) {
		pane, err := st.client.paneGet(ctx, found.PaneID)
		switch {
		case err == nil && pane != nil:
		case err == nil && active == nil:
			found = nil
		default:
			return nil
		}
	}
	var foundName *string
	if found != nil {
		foundName = namePtr(*found)
		st.claimed[found.PaneID] = struct{}{}
		if child {
			kind := h.childKind(ctx, st.client, *found, bot.Kind)
			if err := h.refreshChildKind(ctx, st.host, &bot, found.PaneID, kind); err != nil {
				return err
			}
		}
	}
	p := parent{agentName: computed, bot: bot}
	if foundName != nil {
		p.agentName = *foundName
	}
	if found != nil {
		tab := found.TabID
		p.tabID = &tab
	}
	st.parents[idx] = p
	switch {
	case active != nil && found != nil:
		if err := h.keepRun(ctx, st, bot, *active, *found, computed, foundName, preserveStopping); err != nil {
			return err
		}
	case active != nil:
		if err := h.agentGone(ctx, st, bot, *active); err != nil {
			return err
		}
	case found != nil:
		if err := h.adoptRun(ctx, st, bot, *found, foundName); err != nil {
			return err
		}
	default:
		if err := h.noRunNoAgent(ctx, st, bot); err != nil {
			return err
		}
	}
	h.deps.Status.EmitBotStatus(ctx, bot.ID)
	return nil
}

func (h *HostPass) projectLabel(ctx context.Context, projectID string) (string, error) {
	var label string
	err := h.read(func(q db.CoreConn) error {
		p, err := db.ProjectByID(ctx, q, projectID)
		if err == nil && p != nil {
			label = p.Label
		}
		return err
	})
	return label, err
}

func (h *HostPass) keepRun(ctx context.Context, st *passState, bot db.Bot, run db.Run, agent ports.HerdrAgentInfo, computed string, foundName *string, preserveStopping bool) error {
	if agent.Name == "" && bot.ManagedBy != managedChild {
		display := computed
		if run.AgentName != nil {
			display = *run.AgentName
		}
		if _, err := st.client.rename(ctx, agent.PaneID, display); err != nil {
			slog.Warn("reconcile: could not restore display name", "host", st.host, "bot", bot.ID, "error", err)
		}
	}
	status := normalizedStatus(agent.Status)
	report := observed.NoReceipt
	if kinds.Harness(bot.Kind) == "claude" && status == statusWorking && paneIs(run, agent.PaneID) {
		report = h.deps.Runs.ClaudeWorkingReport(ctx, run)
	}
	if report == observed.ReportUnknown {
		h.deps.Deferred.ScheduleDeferredPass(st.host)
	}
	var statusArg *string
	if report != observed.ReportIdle && report != observed.ReportUnknown {
		statusArg = &status
	}
	preserve := 0
	if preserveStopping {
		preserve = 1
	}
	terminalArg := terminalPtr(agent)
	if ours := runIdentity(run); ours.NativeSessionID != "" && ours.NativeSessionID != agent.PaneIdentity().NativeSessionID {
		terminalArg = nil
	}
	if err := h.write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, sqlKeepRun, agent.PaneID, agent.WorkspaceID, agent.TabID, statusArg, foundName, st.session,
			agentSessionPtr(agent), terminalArg, preserve, run.ID); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, sqlClearSleep, run.ID)
		return err
	}); err != nil {
		return err
	}
	if run.PaneID != nil && *run.PaneID != agent.PaneID {
		h.deps.Watch.UnwatchPane(ctx, st.host, st.session, *run.PaneID)
	}
	h.deps.Watch.WatchPane(ctx, st.host, st.session, agent.PaneID)
	if bot.Kind == "codex" {
		h.deps.Watch.ScheduleCodexNoticeCapture(bot.ID, run.ID)
	}
	h.deps.Watch.SpawnAdoptedCapture(run.ID, bot.ID)
	h.syncPaneModel(ctx, st.host, st.client, bot, agent)
	slog.Info("reconcile: kept active run", "host", st.host, "bot", bot.Name, "run", run.ID, "pane", agent.PaneID)
	return nil
}

func (h *HostPass) agentGone(ctx context.Context, st *passState, bot db.Bot, run db.Run) error {
	slog.Info("reconcile: agent gone, marking run exited", "host", st.host, "bot", bot.Name, "run", run.ID)
	exit := h.deps.Runs.MarkRunExited(ctx, run.ID, reasonAgentGone)
	switch {
	case exit == queue.ExitNotRecorded:
		slog.Warn("reconcile: the run's exit was not recorded; bot left as is, will look again", "host", st.host, "bot", bot.Name, "run", run.ID)
		h.deps.Deferred.ScheduleDeferredPass(st.host)
	case bot.ManagedBy != managedChild && bot.Autostart == 1 && (exit == queue.ExitRecorded || exit == queue.ExitTurnOwed):
		st.lost = append(st.lost, Lost{BotID: bot.ID, RunID: run.ID})
	case bot.ManagedBy == managedChild && h.mayRetireChild(ctx, st.host, bot):
		why, err := h.retireWhy(ctx, st, bot, whyAgentGone)
		if err != nil {
			return err
		}
		return h.retireChild(ctx, st.host, bot, why)
	}
	return nil
}

func (h *HostPass) noRunNoAgent(ctx context.Context, st *passState, bot db.Bot) error {
	if bot.ManagedBy != managedChild || !h.mayRetireChild(ctx, st.host, bot) {
		return nil
	}
	ended, err := h.count(ctx, sqlEndedRunCount, bot.ID)
	if err != nil || ended == 0 {
		return err
	}
	why, err := h.retireWhy(ctx, st, bot, whyRunAlreadyEnded)
	if err != nil {
		return err
	}
	return h.retireChild(ctx, st.host, bot, why)
}

func (h *HostPass) retireWhy(ctx context.Context, st *passState, bot db.Bot, fallback string) (string, error) {
	if st.hintsErr != nil {
		return fallback, nil
	}
	replaced, err := h.parentReplacedChild(ctx, st, bot)
	if err != nil {
		return "", err
	}
	if replaced {
		return whyParentReplaced, nil
	}
	return fallback, nil
}

func (h *HostPass) adoptRun(ctx context.Context, st *passState, bot db.Bot, agent ports.HerdrAgentInfo, foundName *string) error {
	if h.deps.Hosts.Isolated() {
		slog.Error("隔離實例不認領既有 pane（hook 指向別的資料目錄）；要在這顆 daemon 底下跑就重啟這顆 bot", "host", st.host, "bot", bot.Name, "pane", agent.PaneID)
		return nil
	}
	runID := db.NewULID()
	status := normalizedStatus(agent.Status)
	now := db.Now()
	if err := h.write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, sqlAdoptRun, runID, bot.ID, status, agent.WorkspaceID, agent.PaneID, agent.TabID, foundName, st.session,
			agentSessionPtr(agent), terminalPtr(agent), now, now); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, sqlBindProjectWS, agent.WorkspaceID, bot.ProjectID); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, sqlClearSleep, runID)
		return err
	}); err != nil {
		return err
	}
	h.deps.Watch.WatchPane(ctx, st.host, st.session, agent.PaneID)
	if bot.Kind == "codex" {
		h.deps.Watch.ScheduleCodexNoticeCapture(bot.ID, runID)
	}
	h.deps.Watch.SpawnAdoptedCapture(runID, bot.ID)
	h.syncPaneModel(ctx, st.host, st.client, bot, agent)
	slog.Info("reconcile: adopted existing agent", "host", st.host, "bot", bot.Name, "run", runID, "pane", agent.PaneID)
	return nil
}

func (h *HostPass) retireChild(ctx context.Context, host string, bot db.Bot, why string) error {
	unreadable, err := h.deps.Retire.RetireChild(ctx, bot.ID, why)
	if err != nil {
		return err
	}
	if unreadable {
		h.deps.Deferred.ScheduleDeferredPass(host)
	}
	return nil
}

func (h *HostPass) mayRetireChild(ctx context.Context, host string, bot db.Bot) bool {
	reason, err := h.deps.Retire.RetirementBlock(ctx, bot.ID)
	switch {
	case err != nil:
		slog.Warn("reconcile: cannot read child retirement guards; child kept this pass", "host", host, "bot", bot.Name, "error", err)
		h.deps.Deferred.ScheduleDeferredPass(host)
		return false
	case reason != nil:
		slog.Info("reconcile: child kept by a persisted retirement guard", "host", host, "bot", bot.Name, "reason", *reason)
		return false
	}
	active, err := h.deps.Retire.HerdrMaintenanceActive(ctx)
	switch {
	case err != nil:
		slog.Warn("reconcile: cannot read the herdr maintenance state; child kept this pass, will look again", "host", host, "bot", bot.Name, "error", err)
		h.deps.Deferred.ScheduleDeferredPass(host)
		return false
	case active:
		slog.Info("reconcile: herdr maintenance in progress, child kept", "host", host, "bot", bot.Name)
		return false
	}
	return true
}

func (h *HostPass) parentReplacedChild(ctx context.Context, st *passState, child db.Bot) (bool, error) {
	if child.ParentBotID == nil {
		return false, nil
	}
	childRun, err := h.runByQuery(ctx, sqlChildLatestRun, child.ID, st.session, st.session)
	if err != nil {
		return false, err
	}
	if childRun == nil || childRun.PaneID == nil {
		return false, nil
	}
	if pane, err := st.client.paneGet(ctx, *childRun.PaneID); err != nil || pane != nil {
		return false, nil
	}
	ids, err := h.ids(ctx, sqlLiveParentOnHost, *child.ParentBotID, st.host)
	if err != nil {
		return false, err
	}
	if len(ids) == 0 {
		return false, nil
	}
	var par *db.Bot
	if err := h.read(func(q db.CoreConn) error {
		var err error
		par, err = db.Fetch[db.Bot](ctx, q, ids[0])
		return err
	}); err != nil {
		return false, err
	}
	if par == nil || (par.HerdrSession != nil && *par.HerdrSession != st.session) {
		return false, nil
	}
	run, err := h.activeRun(ctx, par.ID)
	if err != nil {
		return false, err
	}
	if run == nil || (run.HerdrSession != nil && *run.HerdrSession != st.session) {
		return false, nil
	}
	var parentAgent *ports.HerdrAgentInfo
	for i := range st.agents {
		if matchesRun(*run, st.agents[i], par.ManagedBy == managedChild) {
			parentAgent = &st.agents[i]
			break
		}
	}
	if parentAgent == nil {
		return false, nil
	}
	for _, a := range st.agents {
		if st.isClaimed(a.PaneID) || a.PaneID == parentAgent.PaneID {
			continue
		}
		if st.hints[a.PaneID] == par.ID {
			return true, nil
		}
	}
	return false, nil
}
