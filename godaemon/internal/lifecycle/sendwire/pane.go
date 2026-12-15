package sendwire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const HandedOffSQL = "SELECT p.handed_off_to FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?"

type paneClient struct {
	w       *Wiring
	fence   ports.HostFence
	session ports.SessionID
}

func (c *paneClient) herdr() ports.HerdrPort { return c.w.env.RT.HerdrPort }

func (c *paneClient) Fence() ports.HostFence { return c.fence }

func (c *paneClient) Current(ctx context.Context) bool { return c.w.current(ctx, c.fence) }

func (c *paneClient) PaneRead(ctx context.Context, pane, source string, lines uint32) (prompt.PaneRead, error) {
	r, err := c.herdr().PaneRead(ctx, c.fence, c.session, pane, ports.PaneReadSource(source), lines)
	if err != nil {
		return prompt.PaneRead{}, err
	}
	return prompt.PaneRead{PaneID: r.PaneID, Source: r.Source, Text: r.Text}, nil
}

func (c *paneClient) ReadStyled(ctx context.Context, pane, source string, lines uint32) (string, error) {
	r, err := c.herdr().PaneReadANSI(ctx, c.fence, c.session, pane, ports.PaneReadSource(source), lines)
	if err != nil {
		return "", err
	}
	if r.PaneID != "" && r.PaneID != pane {
		return "", errors.New("pane.read returned pane " + r.PaneID + " while reading " + pane)
	}
	return r.Text, nil
}

func (c *paneClient) ReadSnapshot(ctx context.Context, pane, source string, lines uint32) (composerdraft.Read, error) {
	r, err := c.herdr().PaneReadANSI(ctx, c.fence, c.session, pane, ports.PaneReadSource(source), lines)
	if err != nil {
		return composerdraft.Read{}, err
	}
	return composerdraft.Read{PaneID: r.PaneID, Source: r.Source, Format: r.Format, Text: r.Text}, nil
}

func (c *paneClient) ReadComposer(ctx context.Context, pane string) (string, error) {
	return c.ReadStyled(ctx, pane, scanSource, scanLines)
}

func (c *paneClient) ReadVisible(ctx context.Context, pane string, lines uint32) (string, error) {
	r, err := c.herdr().PaneRead(ctx, c.fence, c.session, pane, ports.PaneReadVisible, lines)
	return r.Text, err
}

func (c *paneClient) PaneSendKeys(ctx context.Context, pane string, keys []string) error {
	return c.herdr().PaneSendKeys(ctx, c.fence, c.session, pane, keys)
}

func (c *paneClient) SendKeys(ctx context.Context, pane string, keys []string) error {
	return c.PaneSendKeys(ctx, pane, keys)
}

func (c *paneClient) PaneSendText(ctx context.Context, pane, text string) error {
	return c.herdr().PaneSendText(ctx, c.fence, c.session, pane, text)
}

func (c *paneClient) SendText(ctx context.Context, pane, text string) error {
	return c.PaneSendText(ctx, pane, text)
}

func (c *paneClient) AgentSendKeys(ctx context.Context, target string, keys []string) error {
	return c.herdr().AgentSendKeys(ctx, c.fence, c.session, target, keys)
}

func (c *paneClient) WaitForOutput(ctx context.Context, pane, source string, lines uint32, needle string, timeout time.Duration) (bool, error) {
	return c.herdr().PaneWaitForOutput(ctx, c.fence, c.session, pane, ports.PaneReadSource(source), lines, needle, timeout)
}

func (c *paneClient) ViewportRows(ctx context.Context, pane string) (*uint32, error) {
	return c.herdr().PaneViewportRows(ctx, c.fence, c.session, pane)
}

func (c *paneClient) PaneSize(ctx context.Context, pane string) (uint32, bool, error) {
	l, ok, err := c.herdr().PaneSize(ctx, c.fence, c.session, pane)
	return l.Cols, ok, err
}

func (c *paneClient) Prompt(ctx context.Context, target, text string, timeout time.Duration) error {
	p, ok := c.herdr().(AgentPrompter)
	if !ok {
		return unwired("herdr agent.prompt")
	}
	return p.AgentPrompt(ctx, c.fence, c.session, target, text, timeout)
}

func (c *paneClient) agent(ctx context.Context, target string) (*ports.HerdrAgentInfo, error) {
	return c.herdr().AgentGet(ctx, c.fence, c.session, target)
}

func (c *paneClient) AgentGet(ctx context.Context, target string) (*herdr.AgentInfo, error) {
	a, err := c.agent(ctx, target)
	if err != nil || a == nil {
		return nil, err
	}
	out := agentInfo(*a)
	return &out, nil
}

func (c *paneClient) AgentSessionBound(ctx context.Context, target string) bool {
	a, err := c.agent(ctx, target)
	return err == nil && a != nil && a.AgentSession != nil
}

func (c *paneClient) agentIdle(ctx context.Context, target string) (bool, error) {
	a, err := c.agent(ctx, target)
	if err != nil {
		return false, err
	}
	return a != nil && herdr.AgentStatus(a.Status).Normalized() == herdr.StatusIdle, nil
}

func agentInfo(a ports.HerdrAgentInfo) herdr.AgentInfo {
	out := herdr.AgentInfo{
		TerminalID:            a.TerminalID,
		TerminalTitleStripped: a.TerminalTitleStripped,
		AgentStatus:           herdr.AgentStatus(a.Status),
		WorkspaceID:           a.WorkspaceID,
		TabID:                 a.TabID,
		PaneID:                a.PaneID,
	}
	if a.Name != "" {
		out.Name = &a.Name
	}
	if a.Kind != "" {
		out.Agent = &a.Kind
	}
	if a.AgentSession != nil {
		if raw, err := json.Marshal(a.AgentSession); err == nil {
			out.AgentSession = raw
		}
	}
	return out
}

func sessionOf(a ports.HerdrAgentInfo) string {
	s := a.AgentSession
	if s == nil || (s.Kind != nil && *s.Kind != "id") {
		return ""
	}
	return strings.TrimSpace(s.Value)
}

func (c *paneClient) targetStale(ctx context.Context, run db.Run) bool {
	pane := trimmed(run.PaneID)
	if pane == "" {
		return true
	}
	if other, err := c.agent(ctx, pane); err == nil && other != nil {
		terminal, name := trimmed(run.TerminalID), trimmed(run.AgentName)
		if terminal != "" && name != "" && other.TerminalID != nil && strings.TrimSpace(*other.TerminalID) == terminal && strings.TrimSpace(other.Name) == name {
			return false
		}
		known, theirs := trimmed(run.NativeSessionID), sessionOf(*other)
		if known != "" && theirs != "" && known != theirs {
			return true
		}
		if theirs != "" {
			return false
		}
	}
	ours := trimmed(run.NativeSessionID)
	if ours == "" {
		return false
	}
	agents, err := c.herdr().AgentList(ctx, c.fence, c.session)
	if err != nil {
		return false
	}
	for _, a := range agents {
		if a.PaneID != pane && sessionOf(a) == ours {
			return true
		}
	}
	return false
}

func (c *paneClient) executionTarget(ctx context.Context, run db.Run) (string, error) {
	target := trimmed(run.PaneID)
	if target == "" {
		return "", &ports.LcError{Kind: ports.LcNotFound, Message: "pane"}
	}
	if c.targetStale(ctx, run) {
		return "", ports.NewLcConflict("pane_reused", map[string]any{"run_id": run.ID, "pane_id": target, "sent": false})
	}
	return target, nil
}

type AgentPrompter interface {
	AgentPrompt(ctx context.Context, fence ports.HostFence, session ports.SessionID, target, text string, timeout time.Duration) error
}

func (w *Wiring) current(ctx context.Context, fence ports.HostFence) bool {
	hosts := w.env.RT.HostRuntime
	if hosts == nil {
		return false
	}
	now, err := hosts.CurrentFence(ctx, fence.HostID)
	return err == nil && now != nil && now.SameAuthority(fence)
}

func (w *Wiring) botHost(ctx context.Context, bot string) (ports.HostID, error) {
	var host string
	err := w.env.Store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	return ports.HostID(host), err
}

func (w *Wiring) RefuseHandedOff(ctx context.Context, bot ports.BotID) error {
	var to *string
	err := w.env.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, HandedOffSQL, string(bot))
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&to)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		return upstream(fmt.Sprintf("cannot tell whether bot `%s` was handed off: %v", bot, err))
	}
	if to == nil {
		return nil
	}
	return ports.NewLcConflict("handed_off", map[string]any{
		"bot_id": bot, "handed_off_to": *to,
		"message": "這個專案已移交給 " + *to + " 的 daemon 管理，這裡不替它開、關、送 prompt 或操作 pane；要收回請先清掉專案的「已移交」。",
	})
}

func (w *Wiring) clientForRun(ctx context.Context, run db.Run) (*paneClient, error) {
	noSession := upstream(fmt.Sprintf("no Herdr session is available for run `%s`", run.ID))
	if err := w.RefuseHandedOff(ctx, ports.BotID(run.BotID)); err != nil {
		return nil, err
	}
	hosts := w.env.RT.HostRuntime
	if hosts == nil || w.env.RT.HerdrPort == nil {
		return nil, noSession
	}
	host, err := w.botHost(ctx, run.BotID)
	if err != nil {
		return nil, upstream(err.Error())
	}
	fence, err := hosts.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return nil, noSession
	}
	c, err := w.clientWithFence(ctx, run, *fence)
	var lc *ports.LcError
	if errors.As(err, &lc) && lc.Body["reason"] == "host_superseded" {
		return nil, ports.NewLcConflict("host_changed", map[string]any{"run_id": run.ID, "retryable": true, "sent": false})
	}
	return c, err
}

func (w *Wiring) clientWithFence(ctx context.Context, run db.Run, fence ports.HostFence) (*paneClient, error) {
	hosts := w.env.RT.HostRuntime
	stale := ports.NewLcConflict("host_superseded", map[string]any{"bot_id": run.BotID, "host": fence.HostID})
	host, err := w.botHost(ctx, run.BotID)
	if err != nil {
		return nil, upstream(err.Error())
	}
	if host != fence.HostID || !w.current(ctx, fence) {
		return nil, stale
	}
	session := ports.SessionID(str(run.HerdrSession))
	if session == "" {
		found, err := hosts.SessionForBot(ctx, ports.BotID(run.BotID), host)
		if err != nil || found == nil {
			return nil, stale
		}
		session = *found
	}
	connected, cerr := hosts.IsConnected(ctx, fence, session)
	after, err := w.botHost(ctx, run.BotID)
	if err != nil {
		return nil, upstream(err.Error())
	}
	if after != host || !w.current(ctx, fence) {
		return nil, stale
	}
	if cerr != nil || !connected {
		return nil, upstream(fmt.Sprintf("no Herdr session is available for run `%s`", run.ID))
	}
	return &paneClient{w: w, fence: fence, session: session}, nil
}

func (w *Wiring) own(c any) (*paneClient, error) {
	p, ok := c.(*paneClient)
	if !ok || p == nil || p.w != w {
		return nil, upstream("run client was not built by this send wiring")
	}
	return p, nil
}
