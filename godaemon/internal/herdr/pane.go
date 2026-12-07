package herdr

import (
	"encoding/json"
	"errors"
	"time"
)

func (c *Client) PaneList(workspaceID string) ([]PaneInfo, error) {
	params := map[string]any{}
	if workspaceID != "" {
		params["workspace_id"] = workspaceID
	}
	var panes []PaneInfo
	return panes, c.callAs("pane.list", params, "panes", &panes)
}

func (c *Client) PaneGet(paneID string) (*PaneInfo, error) {
	v, err := c.Call("pane.get", map[string]any{"pane_id": paneID})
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
	p, err := c.PaneGet(paneID)
	if err != nil || p == nil || p.Scroll == nil {
		return nil, err
	}
	return p.Scroll.ViewportRows, nil
}

func (c *Client) paneRead(paneID, source string, lines uint32, format string) (PaneRead, error) {
	params := map[string]any{"pane_id": paneID, "source": source, "lines": lines}
	if format != "" {
		params["format"] = format
	}
	var r PaneRead
	if err := c.callAs("pane.read", params, "read", &r); err != nil {
		return PaneRead{}, err
	}
	return NbspToSpace(r), nil
}

func (c *Client) PaneRead(paneID, source string, lines uint32) (PaneRead, error) {
	return c.paneRead(paneID, source, lines, "")
}

func (c *Client) PaneReadANSI(paneID, source string, lines uint32) (PaneRead, error) {
	return c.paneRead(paneID, source, lines, "ansi")
}

func (c *Client) PaneWaitForOutput(paneID, source string, lines uint32, needle string, timeout time.Duration) (bool, error) {
	params := map[string]any{
		"pane_id":    paneID,
		"source":     source,
		"lines":      lines,
		"match":      map[string]any{"type": "substring", "value": needle},
		"timeout_ms": uint64(timeout.Milliseconds()),
	}
	_, err := c.CallTimeout("pane.wait_for_output", params, timeout+3*time.Second)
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
	sent := 0
	for _, piece := range SplitPaste(text, sendTextChunk) {
		if _, err := c.Call("pane.send_text", map[string]any{"pane_id": paneID, "text": piece}); err != nil {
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
