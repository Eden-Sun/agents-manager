package herdr

import (
	"context"
	"encoding/json"
	"fmt"
)

type ProcessInfo struct {
	Argv  []string `json:"argv"`
	Argv0 *string  `json:"argv0"`
	Pid   *int64   `json:"pid"`
}

func (p *ProcessInfo) UnmarshalJSON(b []byte) error {
	if err := rejectNull(b, "process", "argv"); err != nil {
		return err
	}
	type plain ProcessInfo
	var v plain
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*p = ProcessInfo(v)
	return nil
}

type PaneShell struct {
	ShellPID            *int64        `json:"shell_pid"`
	ForegroundProcesses []ProcessInfo `json:"foreground_processes"`
}

func processInfoOf(v json.RawMessage) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(v, &m); err != nil {
		return nil, err
	}
	inner, ok := m["process_info"]
	if !ok {
		return v, nil
	}
	if !present(inner) {
		return nil, fmt.Errorf("herdr pane.process_info 的 process_info 是 null")
	}
	return inner, nil
}

func (c *Client) PaneProcessInfo(paneID string) ([]ProcessInfo, error) {
	return c.PaneProcessInfoContext(context.Background(), paneID)
}

func (c *Client) PaneProcessInfoContext(ctx context.Context, paneID string) ([]ProcessInfo, error) {
	v, err := c.callContext(ctx, "pane.process_info", map[string]any{"pane_id": paneID}, defaultCallTimeout)
	if err != nil {
		return nil, err
	}
	info, err := processInfoOf(v)
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(info, &m); err != nil {
		return nil, err
	}
	list, ok := m["foreground_processes"]
	if !ok {
		return []ProcessInfo{}, nil
	}
	if !present(list) {
		return nil, fmt.Errorf("herdr pane.process_info 的 foreground_processes 是 null")
	}
	var out []ProcessInfo
	if err := json.Unmarshal(list, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) PaneShell(paneID string) (PaneShell, error) {
	return c.PaneShellContext(context.Background(), paneID)
}

func (c *Client) PaneShellContext(ctx context.Context, paneID string) (PaneShell, error) {
	var s PaneShell
	v, err := c.callContext(ctx, "pane.process_info", map[string]any{"pane_id": paneID}, defaultCallTimeout)
	if err != nil {
		return s, err
	}
	info, err := processInfoOf(v)
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(info, &s)
	return s, err
}
