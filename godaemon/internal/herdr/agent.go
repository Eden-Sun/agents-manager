package herdr

import (
	"context"
	"fmt"
	"time"
)

const agentReadyPoll = 500 * time.Millisecond

func (c *Client) AgentList() ([]AgentInfo, error) {
	return c.AgentListContext(context.Background())
}

func (c *Client) AgentListContext(ctx context.Context) ([]AgentInfo, error) {
	timeout := defaultCallTimeout
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
		timeout = time.Until(deadline)
	}
	raw, err := c.callContext(ctx, "agent.list", map[string]any{}, timeout)
	if err != nil {
		return nil, err
	}
	var agents []AgentInfo
	if err := decodeField(raw, "agents", "agent.list", &agents); err != nil {
		return nil, err
	}
	for i := range agents {
		agents[i] = agents[i].folded()
	}
	return agents, nil
}

func (c *Client) AgentRename(target, name string) (AgentInfo, error) {
	var a AgentInfo
	if err := c.callAs("agent.rename", map[string]any{"target": target, "name": name}, "agent", &a); err != nil {
		return AgentInfo{}, err
	}
	return a.folded(), nil
}

func (c *Client) AgentGet(target string) (*AgentInfo, error) {
	return c.AgentGetContext(context.Background(), target)
}

func (c *Client) AgentGetContext(ctx context.Context, target string) (*AgentInfo, error) {
	v, err := c.callContext(ctx, "agent.get", map[string]any{"target": target}, defaultCallTimeout)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	var a AgentInfo
	if err := decodeField(v, "agent", "agent.get", &a); err != nil {
		return nil, err
	}
	folded := a.folded()
	return &folded, nil
}

func (c *Client) AgentStart(name, kind, paneID string, args []string, timeoutMS uint64) (AgentInfo, error) {
	return c.AgentStartContext(context.Background(), name, kind, paneID, args, timeoutMS)
}

func (c *Client) AgentStartContext(ctx context.Context, name, kind, paneID string, args []string, timeoutMS uint64) (AgentInfo, error) {
	folded := make([]string, len(args))
	for i, a := range args {
		folded[i] = FoldNewlines(a)
	}
	params := map[string]any{"name": name, "kind": kind, "pane_id": paneID, "args": FitCommandLine(folded), "timeout_ms": timeoutMS}
	var a AgentInfo
	if err := c.callAsContext(ctx, "agent.start", params, "agent", &a); err != nil {
		return AgentInfo{}, err
	}
	return a, nil
}

func (c *Client) AgentWait(target string, until []AgentStatus, timeoutMS uint64) (AgentInfo, error) {
	return c.AgentWaitContext(context.Background(), target, until, timeoutMS)
}

func (c *Client) AgentWaitContext(ctx context.Context, target string, until []AgentStatus, timeoutMS uint64) (AgentInfo, error) {
	params := map[string]any{"target": target, "until": until, "timeout_ms": timeoutMS}
	v, err := c.callContext(ctx, "agent.wait", params, time.Duration(timeoutMS)*time.Millisecond+5*time.Second)
	if err != nil {
		return AgentInfo{}, err
	}
	var a AgentInfo
	if err := decodeField(v, "agent", "agent.wait", &a); err != nil {
		return AgentInfo{}, err
	}
	return a.folded(), nil
}

func (c *Client) AgentWaitReady(kind, target string, until []AgentStatus, timeoutMS uint64) (AgentInfo, error) {
	return c.AgentWaitReadyContext(context.Background(), kind, target, until, timeoutMS)
}

func (c *Client) AgentWaitReadyContext(ctx context.Context, kind, target string, until []AgentStatus, timeoutMS uint64) (AgentInfo, error) {
	if kind != "codex" {
		return c.AgentWaitContext(ctx, target, until, timeoutMS)
	}
	deadline := time.Now().Add(time.Duration(timeoutMS) * time.Millisecond)
	var last *AgentStatus
	for {
		info, err := c.AgentGetContext(ctx, target)
		if err != nil {
			return AgentInfo{}, err
		}
		if info != nil {
			if !info.LaunchPending && containsStatus(until, info.AgentStatus) {
				return *info, nil
			}
			status := info.AgentStatus
			last = &status
		}
		if time.Now().Add(agentReadyPoll).After(deadline) {
			return AgentInfo{}, fmt.Errorf("agent %s did not reach %v within %d ms (last %v)", target, until, timeoutMS, lastStatus(last))
		}
		if err := sleepContext(ctx, agentReadyPoll); err != nil {
			return AgentInfo{}, err
		}
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func containsStatus(list []AgentStatus, s AgentStatus) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func lastStatus(s *AgentStatus) string {
	if s == nil {
		return "none"
	}
	return string(*s)
}

func (c *Client) AgentPrompt(ctx context.Context, target, text string, timeout time.Duration) error {
	_, err := c.callContext(ctx, "agent.prompt", map[string]string{"target": target, "text": text}, timeout)
	return err
}

func (c *Client) AgentSendKeys(target string, keys []string) error {
	_, err := c.Call("agent.send_keys", map[string]any{"target": target, "keys": keys})
	return err
}
