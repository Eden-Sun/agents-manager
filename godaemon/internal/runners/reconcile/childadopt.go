package reconcile

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/turboapply"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	sqlPaneOccupied     = "SELECT COUNT(*) FROM runs WHERE pane_id = ? AND state IN ('starting','running','stopping') AND bot_id IN (SELECT b.id FROM bots b JOIN projects p ON p.id=b.project_id WHERE p.host=?) AND COALESCE(herdr_session, ?) = ?"
	sqlDeadPanes        = "SELECT DISTINCT r.pane_id, r.tab_id, r.workspace_id FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id WHERE r.pane_id IS NOT NULL AND p.host = ? AND r.state IN ('exited','stopped') AND p.handed_off_to IS NULL AND COALESCE(r.herdr_session, ?) = ? AND NOT EXISTS ( SELECT 1 FROM panes pn WHERE pn.host = ? AND pn.pane_id = r.pane_id AND pn.first_seen > r.ended_at) AND r.pane_id NOT IN ( SELECT r2.pane_id FROM runs r2 JOIN bots b2 ON b2.id = r2.bot_id JOIN projects p2 ON p2.id = b2.project_id WHERE r2.pane_id IS NOT NULL AND p2.host = ? AND r2.state IN ('starting','running','stopping') AND COALESCE(r2.herdr_session, ?) = ?)"
	sqlCodexNoRuntime   = "SELECT r.id, r.pane_id FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id WHERE p.host = ? AND b.kind = 'codex' AND r.state = 'running' AND r.pane_id IS NOT NULL AND p.handed_off_to IS NULL AND r.runtime_model IS NULL AND r.runtime_effort IS NULL AND r.runtime_fast IS NULL"
	sqlRefreshChildKind = "UPDATE bots SET kind = ?, identity = NULL, model = NULL, effort = NULL, fast = 0 WHERE id = ? AND managed_by = 'child'"
	sqlResetRunRuntime  = "UPDATE runs SET runtime_model = NULL, runtime_effort = NULL, runtime_fast = NULL, runtime_identity = NULL WHERE bot_id = ? AND state IN ('starting','running','stopping')"
	sqlParentOwner      = "SELECT b.project_id, b.deleted_at, p.deleted_at FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?"
	sqlNativeChildIDs   = "SELECT b.id FROM bots b JOIN runs r ON r.bot_id=b.id WHERE b.project_id=? AND b.parent_bot_id=? AND b.managed_by='child' AND b.deleted_at IS NULL AND r.herdr_session=? AND r.native_session_id=? AND b.kind=? GROUP BY b.id"
	sqlReuseChild       = "UPDATE bots SET cwd = COALESCE(?, cwd), identity = CASE WHEN kind = ? THEN identity ELSE NULL END, model = CASE WHEN kind = ? THEN model ELSE NULL END, effort = CASE WHEN kind = ? THEN effort ELSE NULL END, fast = CASE WHEN kind = ? THEN fast ELSE 0 END, kind = ? WHERE id = ?"
	sqlNameTaken        = "SELECT COUNT(*) FROM bots WHERE project_id = ? AND name = ? AND deleted_at IS NULL"
	sqlInsertChild      = "INSERT INTO bots (id, project_id, name, kind, model, effort, fast, persona, args_json, autostart, inject_hooks, auto_approve, identity, env_json, managed_by, cwd, herdr_session, parent_bot_id, hook_token, created_at) VALUES (?,?,?,?,NULL,NULL,0,NULL,'[]',0,0,1,?,'{}','child',?,?,?,?,?)"
	sqlChildRun         = "INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, tab_id, adopted, agent_name, herdr_session, native_session_id, terminal_id, started_at, agent_status_since) VALUES (?,?,'running',?,?,?,?,1,?,?,?,?,?,?)"
	sqlExpiry           = "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', expires_at), expires_at)"
	sqlPendingCreds     = "SELECT spawn_id,parent_bot_id,child_name FROM child_credentials WHERE host=? AND herdr_session=? AND pane_id=? AND state='pending' AND " + sqlExpiry + ">?"
	sqlActivateCred     = "UPDATE child_credentials SET state='active',child_bot_id=?,run_id=? WHERE spawn_id=? AND state='pending' AND " + sqlExpiry + ">?"
	sqlRevokeCred       = "UPDATE child_credentials SET state='revoked' WHERE spawn_id=? AND state='pending'"
	sqlProjectManager   = "SELECT id FROM bots WHERE project_id=? AND role='manager' AND managed_by='user' AND deleted_at IS NULL LIMIT 1"
	sqlAgyRuntimeModel  = "UPDATE runs SET runtime_model = ? WHERE bot_id = ? AND state IN ('starting','running') AND runtime_model IS NULL"
	sqlTurboParentRun   = "SELECT 1 FROM runs WHERE bot_id = ? AND state IN ('starting','running','stopping') AND policy_rev LIKE ? LIMIT 1"
	sqlChildModel       = "UPDATE bots SET model = COALESCE(?, model), effort = CASE WHEN ? = 1 AND EXISTS ( SELECT 1 FROM runs WHERE runs.bot_id = bots.id AND runs.state IN ('starting','running','stopping') AND runs.runtime_effort IS NOT NULL ) THEN effort ELSE COALESCE(?, effort) END, fast = CASE WHEN kind = 'codex' AND EXISTS ( SELECT 1 FROM runs WHERE runs.bot_id = bots.id AND runs.state IN ('starting','running','stopping') AND runs.runtime_fast IS NOT NULL ) THEN fast ELSE COALESCE(?, fast) END WHERE id = ?"

	msgIsolatedChild    = "隔離實例不認領既有子 agent（`%s` 的 hook 指向別的資料目錄）；請在這顆 daemon 底下重開"
	msgParentGone       = "parent bot or project was deleted before adopting `%s`"
	msgAmbiguousNative  = "ambiguous child native identity"
	msgChildStillActive = "child `%s` still has active run `%s` under agent `%s`"
	msgBothNamesTaken   = "both `%s` and `%s` are already live bots in this project"
	msgCredMismatch     = "child 憑證的 parent 或名稱與認領結果不符：pane %s、agent %s"
	msgExpertChild      = "專家模式發現非管理者 %s 開出 child %s；已追蹤此 child，請檢查派工來源。"
)

func (h *HostPass) adoptStrangers(ctx context.Context, st *passState, labels map[string]string, footprint AgentCover, snap hostSnapshot) error {
	strangers := st.agents
	hints := st.hints
	if st.hintsErr != nil {
		for _, a := range st.agents {
			if !st.isClaimed(a.PaneID) {
				slog.Warn("reconcile: cannot read spawn hints; adopting no new child this pass, will look again", "host", st.host, "error", st.hintsErr)
				h.deps.Deferred.ScheduleDeferredPass(st.host)
				break
			}
		}
		hints, strangers = map[string]string{}, nil
	}
	owned, shared, err := h.deps.Survey.Shared(ctx, st.host)
	if err != nil {
		return err
	}
	newChildren := 0
	for _, agent := range strangers {
		if agent.PaneID == "" || footprint.CoversAgent(agent) || (shared && !owned.CoversAgent(agent)) {
			continue
		}
		name := agent.Name
		if name == "" {
			occupied, err := h.count(ctx, sqlPaneOccupied, agent.PaneID, st.host, st.session, st.session)
			if err != nil {
				return err
			}
			if occupied > 0 {
				continue
			}
			renamed, ok := h.nameUnnamedChild(ctx, st, agent, hints)
			if !ok {
				continue
			}
			name = renamed
		}
		if st.isClaimed(agent.PaneID) {
			continue
		}
		bid, hinted := hints[agent.PaneID]
		if !hinted {
			continue
		}
		var entry *parent
		for i := range st.parents {
			if st.parents[i].bot.ID == bid {
				entry = &st.parents[i]
				break
			}
		}
		if entry == nil {
			continue
		}
		par := entry.bot
		raw := childNameFromAgent(name)
		if n := prefixScore(entry.agentName, name); n > 0 {
			if suffix := name[n+1:]; lcaux.ValidBotName(suffix) {
				raw = suffix
			}
		}
		childName := shortChildName(labels[par.ProjectID], raw)
		kind := h.childKind(ctx, st.client, agent, par.Kind)
		botID, err := h.adoptChild(ctx, st, agent, name, par, childName, kind)
		if err != nil {
			slog.Warn("reconcile: could not adopt a spawned child agent this pass", "host", st.host, "parent", par.Name, "agent", name, "pane", agent.PaneID, "error", err)
			continue
		}
		st.claimed[agent.PaneID] = struct{}{}
		h.deps.Hints.Consume(ctx, st.host, agent.PaneID)
		emit(ctx, h.deps.Events, "bot_changed", map[string]any{"bot_id": botID})
		h.deps.Status.EmitBotStatus(ctx, botID)
		newChildren++
		slog.Info("reconcile: adopted a spawned child agent", "host", st.host, "parent", par.Name, "child", childName, "agent", name, "pane", agent.PaneID, "hinted", true)
	}
	if newChildren > 0 {
		emit(ctx, h.deps.Events, "project_changed", map[string]any{})
	}
	if err := h.closeDeadPanes(ctx, st, owned, shared, snap); err != nil {
		return err
	}
	h.fillCodexRuntime(ctx, st.host, st.client)
	complete, panes, err := h.deps.Survey.ScanPanesSnapshot(ctx, st.host, snap.raw)
	switch {
	case err != nil:
		slog.Warn("non-agent pane scan failed", "host", st.host, "error", err)
	case !complete:
		slog.Info("pane 事實不完整，這一輪不跑 pane GC 與通知", "host", st.host, "panes", panes)
	default:
		if k, err := h.deps.Survey.GCPanes(ctx, st.host); err != nil {
			slog.Warn("pane GC failed", "host", st.host, "error", err)
		} else if k > 0 {
			slog.Info("pane GC 關掉了閒置的 shell pane", "host", st.host, "closed", k)
		}
		if err := h.deps.Survey.NotifyUnownedAndOrphans(ctx, st.host); err != nil {
			slog.Warn("pane 通知失敗", "host", st.host, "error", err)
		}
	}
	return nil
}

func (h *HostPass) closeDeadPanes(ctx context.Context, st *passState, owned SharedOwned, shared bool, snap hostSnapshot) error {
	type dead struct {
		pane    string
		tab, ws *string
	}
	var rows []dead
	if err := h.read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, sqlDeadPanes, st.host, st.session, st.session, st.host, st.host, st.session, st.session)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var d dead
			if err := r.Scan(db.StrictDests(&d.pane, &d.tab, &d.ws)...); err != nil {
				return err
			}
			rows = append(rows, d)
		}
		return r.Err()
	}); err != nil {
		return err
	}
	notOurs := func(pane string) bool {
		if !shared {
			return false
		}
		for _, p := range snap.panes {
			if id, _ := p["pane_id"].(string); id == pane && owned.CoversPane(p) {
				return false
			}
		}
		return true
	}
	for _, d := range rows {
		if slices.Contains(snap.livePanes, d.pane) && !slices.Contains(snap.panesWithAgent, d.pane) && !notOurs(d.pane) {
			slog.Info("reconcile: closing orphan pane", "host", st.host, "pane_id", d.pane)
			h.closePaneAndTab(ctx, st.client, d.ws, d.tab, d.pane)
		}
	}
	return nil
}

func (h *HostPass) closePaneAndTab(ctx context.Context, c passClient, ws, tab *string, pane string) {
	_ = c.h.PaneClose(ctx, c.fence, c.session, pane)
	if ws == nil || tab == nil || strings.TrimSpace(*ws) == "" || strings.TrimSpace(*tab) == "" {
		return
	}
	tabs, err := c.h.TabList(ctx, c.fence, c.session, *ws)
	if err != nil {
		slog.Debug("tab.list failed; leaving the tab alone", "error", err)
		return
	}
	for _, t := range tabs {
		if t.ID == *tab {
			if t.PaneCount == 0 {
				if _, err := c.h.TabClose(ctx, c.fence, c.session, *tab); err != nil {
					slog.Debug("tab.close failed", "error", err)
				}
			}
			return
		}
	}
}

func (h *HostPass) nameUnnamedChild(ctx context.Context, st *passState, agent ports.HerdrAgentInfo, hints map[string]string) (string, bool) {
	bid, ok := hints[agent.PaneID]
	if !ok {
		return "", false
	}
	var par *parent
	for i := range st.parents {
		if st.parents[i].tabID != nil && st.parents[i].bot.ID == bid {
			par = &st.parents[i]
			break
		}
	}
	if par == nil {
		return "", false
	}
	procs, _ := st.client.processes(ctx, agent.PaneID)
	var argvName *string
	for _, p := range procs {
		if n, ok := argvAgentName(argvOf(p)); ok {
			argvName = &n
			break
		}
	}
	suffix, ok := unnamedChildSuffixFrom(agent.PaneID, par.agentName, argvName)
	if !ok {
		return "", false
	}
	name := par.agentName + "-" + suffix
	renamed, err := st.client.rename(ctx, agent.PaneID, name)
	if err != nil {
		slog.Warn("reconcile: could not name an unnamed spawned agent; leaving it for the next pass", "host", st.host, "parent", par.bot.Name, "pane", agent.PaneID, "agent", name, "error", err)
		return "", false
	}
	slog.Info("reconcile: gave an unnamed spawned agent a herdr name so it can be adopted", "host", st.host, "parent", par.bot.Name, "pane", agent.PaneID, "agent", name)
	if renamed.Name != "" {
		return renamed.Name, true
	}
	return name, true
}

func (h *HostPass) childKind(ctx context.Context, c passClient, agent ports.HerdrAgentInfo, fallback string) string {
	if fallback == kinds.MuseClaude && agent.Kind == "claude" {
		return kinds.MuseClaude
	}
	kind := agent.Kind
	if k, ok := knownKind(&kind); ok {
		return k
	}
	if procs, err := c.processes(ctx, agent.PaneID); err == nil {
		for _, p := range procs {
			if k, ok := kindFromArgv(argvOf(p)); ok {
				return k
			}
		}
	}
	return fallback
}

func (h *HostPass) refreshChildKind(ctx context.Context, host string, bot *db.Bot, paneID, kind string) error {
	if bot.ManagedBy != managedChild || bot.Kind == kind {
		return nil
	}
	if bot.Kind == kinds.MuseClaude && kind == "claude" {
		return nil
	}
	changed := false
	if err := h.write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlRefreshChildKind, kind, bot.ID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		changed = true
		_, err = q.ExecContext(ctx, sqlResetRunRuntime, bot.ID)
		return err
	}); err != nil {
		return err
	}
	if !changed {
		return nil
	}
	h.deps.Models.ResetProbe(host, bot.ID, paneID)
	bot.Kind, bot.Identity, bot.Model, bot.Effort, bot.Fast = kind, nil, nil, nil, 0
	emit(ctx, h.deps.Events, "bot_changed", map[string]any{"bot_id": bot.ID})
	return nil
}

func (h *HostPass) adoptChild(ctx context.Context, st *passState, agent ports.HerdrAgentInfo, name string, par db.Bot, childName, kind string) (string, error) {
	if h.deps.Hosts.Isolated() {
		return "", fmt.Errorf(msgIsolatedChild, childName)
	}
	guard, err := h.deps.Locks.LockBot(ctx, par.ID)
	if err != nil {
		return "", err
	}
	defer guard.Unlock()
	var ownerProject string
	var botDeleted, projectDeleted *string
	found := false
	if err := h.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlParentOwner, par.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			if err := rows.Scan(db.StrictDests(&ownerProject, &botDeleted, &projectDeleted)...); err != nil {
				return err
			}
		}
		return rows.Err()
	}); err != nil {
		return "", err
	}
	if !found || botDeleted != nil || projectDeleted != nil || ownerProject != par.ProjectID {
		return "", fmt.Errorf(msgParentGone, childName)
	}
	now := db.Now()
	fullName := childNameFromAgent(name)
	native := agentSessionPtr(agent)
	var existing []string
	if native != nil {
		if existing, err = h.ids(ctx, sqlNativeChildIDs, par.ProjectID, par.ID, st.session, *native, kind); err != nil {
			return "", err
		}
	}
	if len(existing) > 1 {
		return "", fmt.Errorf("%s", msgAmbiguousNative)
	}
	var botID string
	useName := childName
	if len(existing) == 1 {
		botID = existing[0]
		r, err := h.activeRun(ctx, botID)
		if err != nil {
			return "", err
		}
		if r != nil {
			return "", fmt.Errorf(msgChildStillActive, childName, r.ID, debugOpt(r.AgentName))
		}
	} else {
		taken := func(n string) (bool, error) {
			c, err := h.count(ctx, sqlNameTaken, par.ProjectID, n)
			return c > 0, err
		}
		t, err := taken(childName)
		if err != nil {
			return "", err
		}
		if t {
			if fullName == childName {
				return "", fmt.Errorf(msgBothNamesTaken, childName, fullName)
			}
			t2, err := taken(fullName)
			if err != nil {
				return "", err
			}
			if t2 {
				return "", fmt.Errorf(msgBothNamesTaken, childName, fullName)
			}
			slog.Info("reconcile: child's short name is already a bot in this project; using its full agent name", "host", st.host, "parent", par.Name, "agent", name, "taken", childName, "using", fullName)
			useName = fullName
		}
		botID = db.NewULID()
	}
	runID := db.NewULID()
	status := normalizedStatus(agent.Status)
	var alert string
	if err := h.write(ctx, func(q db.CoreConn) error {
		var err error
		if len(existing) == 1 {
			_, err = q.ExecContext(ctx, sqlReuseChild, agent.Cwd, kind, kind, kind, kind, kind, botID)
		} else {
			_, err = q.ExecContext(ctx, sqlInsertChild, botID, par.ProjectID, useName, kind, childIdentity(par.Identity, par.Kind, kind), agent.Cwd, st.session, par.ID, db.NewULID(), now)
		}
		if err != nil {
			return err
		}
		alert, err = expertChildAlert(ctx, q, par, childName, botID)
		if err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, sqlChildRun, runID, botID, status, agent.WorkspaceID, agent.PaneID, agent.TabID, name, st.session,
			native, terminalPtr(agent), now, now); err != nil {
			return err
		}
		if err := runstate.CameUp(ctx, q, runID); err != nil {
			return err
		}
		return settleCredentials(ctx, q, st, agent, name, par, botID, runID)
	}); err != nil {
		return "", err
	}
	if alert != "" {
		if err := h.notifyChildManager(ctx, par.ProjectID, alert); err != nil {
			slog.Warn("could not notify manager of adopted child", "bot", botID, "error", err)
		}
	}
	h.deps.Watch.WatchPane(ctx, st.host, st.session, agent.PaneID)
	h.deps.Watch.SpawnAdoptedCapture(runID, botID)
	var child *db.Bot
	_ = h.read(func(q db.CoreConn) error {
		var err error
		child, err = db.Fetch[db.Bot](ctx, q, botID)
		return err
	})
	if child != nil {
		h.syncPaneModel(ctx, st.host, st.client, *child, agent)
	}
	return botID, nil
}

func debugOpt(s *string) string {
	if s == nil {
		return "None"
	}
	return fmt.Sprintf("Some(%q)", *s)
}

func settleCredentials(ctx context.Context, q db.CoreConn, st *passState, agent ports.HerdrAgentInfo, name string, par db.Bot, botID, runID string) error {
	type cred struct{ spawn, parent, name string }
	var pending []cred
	rows, err := q.QueryContext(ctx, sqlPendingCreds, st.host, st.session, agent.PaneID, db.Now())
	if err != nil {
		return err
	}
	for rows.Next() {
		var c cred
		if err := rows.Scan(db.StrictDests(&c.spawn, &c.parent, &c.name)...); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, c := range pending {
		if c.parent == par.ID && c.name == name {
			if _, err := q.ExecContext(ctx, sqlActivateCred, botID, runID, c.spawn, db.Now()); err != nil {
				return err
			}
			continue
		}
		if _, err := q.ExecContext(ctx, sqlRevokeCred, c.spawn); err != nil {
			return err
		}
		pid := par.ID
		msg := fmt.Sprintf(msgCredMismatch, agent.PaneID, name)
		if _, _, err := supervisorinbox.PushInboxTx(ctx, q, "child-credential-mismatch:"+c.spawn, "ops_alert", nil, &pid, nil,
			map[string]any{"message": msg, "spawn_id": c.spawn}); err != nil {
			return err
		}
	}
	return nil
}

func expertChildAlert(ctx context.Context, q db.CoreConn, par db.Bot, childName, botID string) (string, error) {
	project, err := db.ProjectByID(ctx, q, par.ProjectID)
	if err != nil {
		return "", err
	}
	if project == nil || project.Mode != "expert" {
		return "", nil
	}
	if par.Role != nil && *par.Role == "manager" && par.ParentBotID == nil && par.ManagedBy != managedChild {
		return "", nil
	}
	pid := par.ID
	msg := fmt.Sprintf(msgExpertChild, par.Name, childName)
	_, inserted, err := supervisorinbox.PushInboxTx(ctx, q, "expert-unauthorized-child:"+botID, "ops_alert", nil, &pid, nil,
		map[string]any{"project_id": project.ID, "child_id": botID, "message": msg})
	if err != nil || !inserted {
		return "", err
	}
	return msg, nil
}
func (h *HostPass) notifyChildManager(ctx context.Context, projectID, msg string) error {
	managers, err := h.ids(ctx, sqlProjectManager, projectID)
	if err != nil || len(managers) == 0 {
		return err
	}
	conv, err := db.EnsureConversationID(ctx, h.deps.Store, managers[0])
	if err != nil {
		return err
	}
	return h.deps.Models.InsertSystemMessage(ctx, conv, msg)
}

func (h *HostPass) fillCodexRuntime(ctx context.Context, host string, c passClient) {
	type row struct{ run, pane string }
	var rows []row
	if err := h.read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, sqlCodexNoRuntime, host)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var x row
			if err := r.Scan(db.StrictDests(&x.run, &x.pane)...); err != nil {
				return err
			}
			rows = append(rows, x)
		}
		return r.Err()
	}); err != nil {
		slog.Debug("codex runtime probe: query failed", "host", host, "error", err)
		return
	}
	for _, x := range rows {
		if h.misses.backingOff(x.run) {
			continue
		}
		read, err := c.h.PaneRead(ctx, c.fence, c.session, x.pane, ports.PaneReadVisible, 60)
		if err != nil {
			continue
		}
		if _, ok := live.ParseStatusLine(read.Text); !ok {
			h.misses.missed(x.run)
			continue
		}
		h.misses.clear(x.run)
		if h.deps.Models.CorrectRuntimeFromScreen(ctx, x.run, read.Text) {
			slog.Info("codex runtime read off an adopted pane's status line", "host", host, "run", x.run)
		}
	}
}

func (h *HostPass) syncPaneModel(ctx context.Context, host string, c passClient, bot db.Bot, agent ports.HerdrAgentInfo) {
	if bot.ManagedBy != managedChild {
		return
	}
	run, _ := h.activeRun(ctx, bot.ID)
	screenEffortKnown := bot.Kind == "codex" && run != nil && run.RuntimeEffort != nil
	wantEffort := bot.Effort == nil && !screenEffortKnown
	wantModel := bot.Model == nil || wantEffort
	wantIdentity := h.deps.Models.ProbeDue(host, bot.ID, agent.PaneID)
	screenFastKnown := bot.Kind == "codex" && run != nil && run.RuntimeFast != nil
	wantFast := bot.Kind == "codex" && bot.Fast == 0 && !screenFastKnown && run != nil && withinFreshWindow(run.StartedAt, h.now())
	if !wantModel && !wantIdentity && !wantFast {
		return
	}
	procs, err := c.processes(ctx, agent.PaneID)
	if err != nil {
		slog.Debug("pane.process_info unavailable", "bot", bot.Name, "pane", agent.PaneID, "error", err)
		return
	}
	var cli *ports.HerdrProcessInfo
	for i := range procs {
		if k, ok := kindFromArgv(argvOf(procs[i])); ok && k == bot.Kind {
			cli = &procs[i]
			break
		}
	}
	if cli == nil {
		for i := range procs {
			if len(argvOf(procs[i])) > 0 {
				cli = &procs[i]
				break
			}
		}
	}
	if wantIdentity {
		var pid *int64
		if cli != nil {
			pid = cli.PID
		}
		h.deps.Models.SyncChildIdentity(ctx, host, bot, agent.PaneID, pid)
	}
	if !wantModel && !wantFast {
		return
	}
	var argv []string
	if cli != nil {
		argv = argvOf(*cli)
	}
	model, effort := runaux.ModelEffortFromArgv(bot.Kind, argv)
	var fast *int64
	if f, known := runaux.FastFromArgv(bot.Kind, argv); known && f && bot.Fast == 0 && !screenFastKnown {
		one := int64(1)
		fast = &one
	}
	if bot.Kind == "grok" && (model == "" || effort == "") {
		title := ""
		if agent.TerminalTitleStripped != nil {
			title = *agent.TerminalTitleStripped
		}
		tm, te := runaux.GrokTitleModelEffort(title)
		if model == "" {
			model = tm
		}
		if effort == "" {
			effort = te
		}
	}
	if kinds.Harness(bot.Kind) == "claude" && effort == "" && bot.Effort == nil {
		alias := model
		if alias == "" && bot.Model != nil {
			alias = *bot.Model
		}
		if alias != "" {
			if e, err := h.deps.Models.ClaudeDefaultEffort(ctx, host, bot.Identity, alias); err != nil {
				slog.Warn("cannot read the claude settings; child effort left unset", "bot", bot.Name, "host", host, "error", err)
			} else {
				effort = e
			}
		}
	}
	if bot.Kind == "agy" && model != "" {
		m := model
		_ = h.write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, sqlAgyRuntimeModel, m, bot.ID)
			return err
		})
	}
	var modelArg, effortArg *string
	if model != "" && bot.Model == nil && !h.modelFromTurboParent(ctx, bot, model) {
		modelArg = &model
	}
	if effort != "" && wantEffort {
		effortArg = &effort
	}
	if modelArg == nil && effortArg == nil && fast == nil {
		return
	}
	codex := 0
	if bot.Kind == "codex" {
		codex = 1
	}
	if err := h.write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlChildModel, modelArg, codex, effortArg, fast, bot.ID)
		return err
	}); err != nil {
		slog.Warn("cannot record the model a child agent is running", "bot", bot.Name, "error", err)
		return
	}
	slog.Info("reconcile: read the child's model off its argv", "bot", bot.Name, "pane", agent.PaneID)
	emit(ctx, h.deps.Events, "bot_changed", map[string]any{"bot_id": bot.ID})
}

func (h *HostPass) modelFromTurboParent(ctx context.Context, bot db.Bot, model string) bool {
	if bot.ParentBotID == nil || !turboapply.IsTurboModel(model) {
		return false
	}
	found := false
	if err := h.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlTurboParentRun, *bot.ParentBotID, "%"+turboapply.LaunchMark)
		if err != nil {
			return err
		}
		defer rows.Close()
		found = rows.Next()
		return rows.Err()
	}); err != nil {
		slog.Warn("cannot tell whether the parent runs in turbo mode; child model left unset", "bot", bot.Name, "error", err)
		return true
	}
	return found
}
