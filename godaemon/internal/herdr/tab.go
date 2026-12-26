package herdr

import (
	"context"
	"encoding/json"
)

type TabInfo struct {
	TabID     string `json:"tab_id"`
	PaneCount uint32 `json:"pane_count"`
}

func (t *TabInfo) UnmarshalJSON(b []byte) error {
	if err := requireFields(b, "tab", "tab_id"); err != nil {
		return err
	}
	if err := rejectNull(b, "tab", "pane_count"); err != nil {
		return err
	}
	type plain TabInfo
	var v plain
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*t = TabInfo(v)
	return nil
}

func (c *Client) TabCreate(workspaceID, cwd, label string, env any) (PaneInfo, error) {
	var p PaneInfo
	err := c.callAs("tab.create", map[string]any{"workspace_id": workspaceID, "cwd": cwd, "label": label, "focus": false, "env": envParam(env)}, "root_pane", &p)
	return p, err
}

func (c *Client) TabList(workspaceID string) ([]TabInfo, error) {
	return c.TabListContext(context.Background(), workspaceID)
}

func (c *Client) TabListContext(ctx context.Context, workspaceID string) ([]TabInfo, error) {
	var tabs []TabInfo
	err := c.callAsContext(ctx, "tab.list", map[string]any{"workspace_id": workspaceID}, "tabs", &tabs)
	return tabs, err
}

func (c *Client) TabRename(tabID, label string) error {
	_, err := c.Call("tab.rename", map[string]any{"tab_id": tabID, "label": label})
	return err
}

func (c *Client) TabClose(tabID string) (bool, error) {
	_, err := c.Call("tab.close", map[string]any{"tab_id": tabID})
	if err == nil {
		return true, nil
	}
	if isNotFound(err) {
		return false, nil
	}
	return false, err
}
