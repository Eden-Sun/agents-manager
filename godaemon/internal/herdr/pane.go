package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

func (c *Client) PaneList(workspaceID string) ([]PaneInfo, error) {
	return c.PaneListContext(context.Background(), workspaceID)
}

func (c *Client) PaneListContext(ctx context.Context, workspaceID string) ([]PaneInfo, error) {
	params := map[string]any{}
	if workspaceID != "" {
		params["workspace_id"] = workspaceID
	}
	var panes []PaneInfo
	err := c.callAsContext(ctx, "pane.list", params, "panes", &panes)
	return panes, err
}

func (c *Client) PaneGet(paneID string) (*PaneInfo, error) {
	return c.PaneGetContext(context.Background(), paneID)
}

func (c *Client) PaneGetContext(ctx context.Context, paneID string) (*PaneInfo, error) {
	v, err := c.callContext(ctx, "pane.get", map[string]any{"pane_id": paneID}, defaultCallTimeout)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	var p PaneInfo
	if err := json.Unmarshal(fieldOr(v, "pane"), &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (c *Client) PaneViewportRows(paneID string) (*uint32, error) {
	return c.PaneViewportRowsContext(context.Background(), paneID)
}

func (c *Client) PaneViewportRowsContext(ctx context.Context, paneID string) (*uint32, error) {
	p, err := c.PaneGetContext(ctx, paneID)
	if err != nil || p == nil || p.Scroll == nil {
		return nil, err
	}
	return p.Scroll.ViewportRows, nil
}

func (c *Client) paneRead(ctx context.Context, paneID, source string, lines uint32, format string) (PaneRead, error) {
	params := map[string]any{"pane_id": paneID, "source": source, "lines": lines}
	if format != "" {
		params["format"] = format
	}
	var r PaneRead
	if err := c.callAsContext(ctx, "pane.read", params, "read", &r); err != nil {
		return PaneRead{}, err
	}
	return NbspToSpace(r), nil
}

func (c *Client) PaneRead(paneID, source string, lines uint32) (PaneRead, error) {
	return c.PaneReadContext(context.Background(), paneID, source, lines)
}

func (c *Client) PaneReadContext(ctx context.Context, paneID, source string, lines uint32) (PaneRead, error) {
	return c.paneRead(ctx, paneID, source, lines, "")
}

func (c *Client) PaneReadANSI(paneID, source string, lines uint32) (PaneRead, error) {
	return c.PaneReadANSIContext(context.Background(), paneID, source, lines)
}

func (c *Client) PaneReadANSIContext(ctx context.Context, paneID, source string, lines uint32) (PaneRead, error) {
	return c.paneRead(ctx, paneID, source, lines, "ansi")
}

func (c *Client) PaneWaitForOutput(paneID, source string, lines uint32, needle string, timeout time.Duration) (bool, error) {
	return c.PaneWaitForOutputContext(context.Background(), paneID, source, lines, needle, timeout)
}

func (c *Client) PaneWaitForOutputContext(ctx context.Context, paneID, source string, lines uint32, needle string, timeout time.Duration) (bool, error) {
	params := map[string]any{
		"pane_id":    paneID,
		"source":     source,
		"lines":      lines,
		"match":      map[string]any{"type": "substring", "value": needle},
		"timeout_ms": uint64(timeout.Milliseconds()),
	}
	_, err := c.callContext(ctx, "pane.wait_for_output", params, timeout+3*time.Second)
	if err == nil {
		return true, nil
	}
	var herdrErr *HerdrError
	if errors.As(err, &herdrErr) && herdrErr.Code == "timeout" {
		return false, nil
	}
	return false, err
}

func (c *Client) PaneSendText(paneID, text string) error {
	return c.PaneSendTextContext(context.Background(), paneID, text)
}

func (c *Client) PaneSendTextContext(ctx context.Context, paneID, text string) error {
	sent := 0
	for _, piece := range SplitPaste(text, SendTextChunk) {
		if _, err := c.callContext(ctx, "pane.send_text", map[string]any{"pane_id": paneID, "text": piece}, defaultCallTimeout); err != nil {
			if sent > 0 {
				return &PartialPaste{SentBytes: sent, Err: err}
			}
			return err
		}
		sent += len(piece)
	}
	return nil
}

func (c *Client) PaneSendKeys(paneID string, keys []string) error {
	_, err := c.Call("pane.send_keys", map[string]any{"pane_id": paneID, "keys": keys})
	return err
}

func (c *Client) PaneClose(paneID string) error {
	_, err := c.Call("pane.close", map[string]any{"pane_id": paneID})
	return err
}

func (c *Client) PaneFocus(paneID string) error {
	_, err := c.Call("pane.focus", map[string]any{"pane_id": paneID})
	return err
}

func (c *Client) PaneRename(paneID, label string) error {
	_, err := c.Call("pane.rename", map[string]any{"pane_id": paneID, "label": label})
	return err
}

func (c *Client) PaneSplit(targetPaneID, direction, cwd string, env any) (PaneInfo, error) {
	var p PaneInfo
	err := c.callAs("pane.split", map[string]any{"target_pane_id": targetPaneID, "direction": direction, "cwd": cwd, "focus": false, "env": envParam(env)}, "pane", &p)
	return p, err
}

func (c *Client) PaneMoveToNewTab(paneID, label string) (string, string, error) {
	v, err := c.Call("pane.move", map[string]any{"pane_id": paneID, "destination": map[string]any{"type": "new_tab", "label": label}, "focus": false})
	if err != nil {
		return "", "", err
	}
	r := fieldOr(v, "move_result")
	var m struct {
		Pane *struct {
			TabID *string `json:"tab_id"`
		} `json:"pane"`
		PreviousTabID *string `json:"previous_tab_id"`
	}
	if err := json.Unmarshal(r, &m); err != nil {
		return "", "", err
	}
	if m.Pane == nil || m.Pane.TabID == nil {
		return "", "", fmt.Errorf("pane.move result had no pane.tab_id: %s", r)
	}
	previous := ""
	if m.PreviousTabID != nil {
		previous = *m.PreviousTabID
	}
	return *m.Pane.TabID, previous, nil
}
