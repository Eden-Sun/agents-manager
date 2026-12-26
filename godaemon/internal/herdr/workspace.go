package herdr

import (
	"context"
	"encoding/json"
)

type WorkspaceInfo struct {
	WorkspaceID string  `json:"workspace_id"`
	Label       *string `json:"label"`
	PaneCount   uint32  `json:"pane_count"`
}

func (w *WorkspaceInfo) UnmarshalJSON(b []byte) error {
	if err := requireFields(b, "workspace", "workspace_id"); err != nil {
		return err
	}
	if err := rejectNull(b, "workspace", "pane_count"); err != nil {
		return err
	}
	type plain WorkspaceInfo
	var v plain
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*w = WorkspaceInfo(v)
	return nil
}

func (c *Client) WorkspaceList() ([]WorkspaceInfo, error) {
	return c.WorkspaceListContext(context.Background())
}

func (c *Client) WorkspaceListContext(ctx context.Context) ([]WorkspaceInfo, error) {
	var ws []WorkspaceInfo
	err := c.callAsContext(ctx, "workspace.list", map[string]any{}, "workspaces", &ws)
	return ws, err
}

func (c *Client) WorkspaceGet(workspaceID string) (*WorkspaceInfo, error) {
	return c.WorkspaceGetContext(context.Background(), workspaceID)
}

func (c *Client) WorkspaceGetContext(ctx context.Context, workspaceID string) (*WorkspaceInfo, error) {
	v, err := c.callContext(ctx, "workspace.get", map[string]any{"workspace_id": workspaceID}, defaultCallTimeout)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	var w WorkspaceInfo
	if err := json.Unmarshal(fieldOr(v, "workspace"), &w); err != nil {
		return nil, err
	}
	return &w, nil
}

func (c *Client) WorkspaceCreate(cwd, label string, env any) (WorkspaceInfo, PaneInfo, error) {
	v, err := c.Call("workspace.create", map[string]any{"cwd": cwd, "label": label, "focus": false, "env": envParam(env)})
	if err != nil {
		return WorkspaceInfo{}, PaneInfo{}, err
	}
	var ws WorkspaceInfo
	if err := decodeField(v, "workspace", "workspace.create", &ws); err != nil {
		return WorkspaceInfo{}, PaneInfo{}, err
	}
	var pane PaneInfo
	if err := decodeField(v, "root_pane", "workspace.create", &pane); err != nil {
		return WorkspaceInfo{}, PaneInfo{}, err
	}
	return ws, pane, nil
}

func (c *Client) WorkspaceClose(workspaceID string) error {
	_, err := c.Call("workspace.close", map[string]any{"workspace_id": workspaceID})
	return err
}
