package stop

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type client struct {
	h       ports.HerdrPort
	fence   ports.HostFence
	session ports.SessionID
}

func (c client) agentGet(ctx context.Context, target string) (*ports.HerdrAgentInfo, error) {
	return c.h.AgentGet(ctx, c.fence, c.session, target)
}

func (c client) paneGet(ctx context.Context, pane string) (*ports.HerdrPaneInfo, error) {
	return c.h.PaneGet(ctx, c.fence, c.session, pane)
}

func (c client) sendKeys(ctx context.Context, target string, keys ...string) error {
	return c.h.AgentSendKeys(ctx, c.fence, c.session, target, keys)
}

func (s *Service) current(ctx context.Context, fence ports.HostFence) bool {
	now, err := s.d.Hosts.CurrentFence(ctx, fence.HostID)
	return err == nil && now != nil && now.SameAuthority(fence)
}

func noSession(run ports.RunID) *ports.LcError {
	return upstream(fmt.Sprintf("no Herdr session is available for run `%s`", run))
}

func (s *Service) clientForRun(ctx context.Context, run db.Run) (client, error) {
	if err := s.d.Runtime.RefuseHandedOff(ctx, run.BotID); err != nil {
		return client{}, err
	}
	host, err := s.botHost(ctx, run.BotID)
	if err != nil {
		return client{}, up(err)
	}
	fence, err := s.d.Hosts.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return client{}, noSession(run.ID)
	}
	c, err := s.clientWithFence(ctx, run, *fence)
	if e, ok := err.(*ports.LcError); ok && e.Body["reason"] == "host_superseded" {
		return client{}, conflict("host_changed", map[string]any{"run_id": run.ID, "retryable": true, "sent": false})
	}
	return c, err
}

func (s *Service) clientWithFence(ctx context.Context, run db.Run, fence ports.HostFence) (client, error) {
	stale := conflict("host_superseded", map[string]any{"bot_id": run.BotID, "host": fence.HostID})
	host, err := s.botHost(ctx, run.BotID)
	if err != nil {
		return client{}, up(err)
	}
	if host != fence.HostID || !s.current(ctx, fence) {
		return client{}, stale
	}
	session := str(run.HerdrSession)
	if session == "" {
		bot, err := fetch[db.Bot](ctx, s, run.BotID)
		if err != nil {
			return client{}, up(err)
		}
		if bot == nil {
			return client{}, notFound("bot")
		}
		found, err := s.d.Hosts.SessionForBot(ctx, bot.ID, host)
		if err != nil || found == nil {
			return client{}, stale
		}
		session = *found
	}
	connected, err := s.d.Hosts.IsConnected(ctx, fence, session)
	after, herr := s.botHost(ctx, run.BotID)
	if herr != nil {
		return client{}, up(herr)
	}
	if after != host || !s.current(ctx, fence) {
		return client{}, stale
	}
	if err != nil || !connected {
		return client{}, noSession(run.ID)
	}
	return client{h: s.d.Herdr, fence: fence, session: session}, nil
}

func herdrSessionID(a ports.HerdrAgentInfo) string {
	s := a.AgentSession
	if s == nil || (s.Kind != nil && *s.Kind != "id") {
		return ""
	}
	return strings.TrimSpace(s.Value)
}

func isRunAgent(a ports.HerdrAgentInfo, run db.Run) bool {
	terminal, name := trimmed(run.TerminalID), trimmed(run.AgentName)
	if terminal == "" || name == "" {
		return false
	}
	return a.TerminalID != nil && strings.TrimSpace(*a.TerminalID) == terminal && strings.TrimSpace(a.Name) == name
}

func otherAgentIsForeign(other ports.HerdrAgentInfo, known string) bool {
	known = strings.TrimSpace(known)
	theirs := herdrSessionID(other)
	return known != "" && theirs != "" && known != theirs
}

func (c client) sessionMovedElsewhere(ctx context.Context, run db.Run, pane string) (bool, error) {
	ours := trimmed(run.NativeSessionID)
	if ours == "" {
		return false, nil
	}
	agents, err := c.h.AgentList(ctx, c.fence, c.session)
	if err != nil {
		return false, err
	}
	for _, a := range agents {
		if a.PaneID != pane && herdrSessionID(a) == ours {
			return true, nil
		}
	}
	return false, nil
}

func (c client) paneTargetStale(ctx context.Context, run db.Run) bool {
	pane := trimmed(run.PaneID)
	if pane == "" {
		return true
	}
	if other, err := c.agentGet(ctx, pane); err == nil && other != nil {
		if isRunAgent(*other, run) {
			return false
		}
		if otherAgentIsForeign(*other, str(run.NativeSessionID)) {
			return true
		}
		if herdrSessionID(*other) != "" {
			return false
		}
	}
	moved, err := c.sessionMovedElsewhere(ctx, run, pane)
	return err == nil && moved
}

func paneReusedMoveErr(run db.Run, pane string) error {
	return conflict("pane_reused", map[string]any{
		"run_id":  run.ID,
		"pane_id": pane,
		"sent":    false,
		"message": "pane 編號已被重用，身分與紀錄不符，已拒絕搬移並觸發對帳",
	})
}

func (c client) checkMoveTarget(ctx context.Context, run db.Run, info *ports.HerdrPaneInfo) error {
	pane := trimmed(run.PaneID)
	if pane == "" {
		return notFound("pane")
	}
	if ws := trimmed(run.WorkspaceID); ws != "" && info.WorkspaceID != ws {
		return paneReusedMoveErr(run, pane)
	}
	other, err := c.agentGet(ctx, pane)
	if err != nil {
		return up(err)
	}
	if other == nil || info.Agent == nil || strings.TrimSpace(*info.Agent) == "" {
		return paneReusedMoveErr(run, pane)
	}
	if other.PaneID != "" && other.PaneID != pane {
		return paneReusedMoveErr(run, pane)
	}
	if !isRunAgent(*other, run) {
		if terminal := trimmed(run.TerminalID); terminal != "" && trimmed(other.TerminalID) != terminal {
			return paneReusedMoveErr(run, pane)
		}
		if name := trimmed(run.AgentName); name != "" && strings.TrimSpace(other.Name) != "" && strings.TrimSpace(other.Name) != name {
			return paneReusedMoveErr(run, pane)
		}
		if otherAgentIsForeign(*other, str(run.NativeSessionID)) {
			return paneReusedMoveErr(run, pane)
		}
	}
	moved, err := c.sessionMovedElsewhere(ctx, run, pane)
	if err != nil {
		return up(err)
	}
	if moved {
		return paneReusedMoveErr(run, pane)
	}
	return nil
}

func (c client) paneIDReused(ctx context.Context, run db.Run) bool {
	pane := trimmed(run.PaneID)
	if pane == "" {
		return false
	}
	other, err := c.agentGet(ctx, pane)
	if err != nil || other == nil || isRunAgent(*other, run) || !otherAgentIsForeign(*other, str(run.NativeSessionID)) {
		return false
	}
	agents, err := c.h.AgentList(ctx, c.fence, c.session)
	if err != nil {
		return false
	}
	for _, a := range agents {
		if herdrSessionID(a) == trimmed(run.NativeSessionID) {
			return false
		}
	}
	return true
}

func (c client) executionTarget(ctx context.Context, run db.Run) (string, error) {
	target := trimmed(run.PaneID)
	if target == "" {
		return "", notFound("pane")
	}
	if c.paneTargetStale(ctx, run) {
		return "", conflict("pane_reused", map[string]any{"run_id": run.ID, "pane_id": target, "sent": false})
	}
	return target, nil
}

func (c client) closeTabIfEmpty(ctx context.Context, workspace, tab string) {
	tabs, err := c.h.TabList(ctx, c.fence, c.session, workspace)
	if err != nil {
		slog.Debug("tab.list failed; leaving the tab alone", "workspace_id", workspace, "tab_id", tab, "error", err)
		return
	}
	for _, t := range tabs {
		if t.ID != tab {
			continue
		}
		if t.PaneCount == 0 {
			if _, err := c.h.TabClose(ctx, c.fence, c.session, tab); err != nil {
				slog.Debug("tab.close failed", "tab_id", tab, "error", err)
			}
		}
		return
	}
}

func (c client) closePaneAndTab(ctx context.Context, run db.Run, pane string) {
	_ = c.h.PaneClose(ctx, c.fence, c.session, pane)
	if trimmed(run.WorkspaceID) != "" && trimmed(run.TabID) != "" {
		c.closeTabIfEmpty(ctx, *run.WorkspaceID, *run.TabID)
	}
}

func tabLabel(bot db.Bot) string {
	if n := strings.TrimSpace(bot.Name); n != "" {
		return n
	}
	return "bot"
}

func (s *Service) RunAlive(ctx context.Context, run db.Run) bool {
	target := trimmed(run.PaneID)
	if target == "" {
		return false
	}
	c, err := s.clientForRun(ctx, run)
	if err != nil {
		return true
	}
	if c.paneIDReused(ctx, run) {
		return false
	}
	p, err := c.paneGet(ctx, target)
	if err == nil && p == nil {
		return false
	}
	if err == nil && p.Agent != nil {
		return true
	}
	a, err := c.agentGet(ctx, target)
	return !(err == nil && a == nil)
}

func paneKey(host ports.HostID, session ports.SessionID, pane string) messages.PaneKey {
	return messages.PaneKey{Host: host, Session: session, Pane: pane}
}
