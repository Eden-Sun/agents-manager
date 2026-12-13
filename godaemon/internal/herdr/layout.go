package herdr

import (
	"context"
	"encoding/json"
	"strconv"
)

type LayoutPane struct {
	PaneID string
	Width  uint32
	Height uint32
}

type rawLayoutPane struct {
	PaneID *string `json:"pane_id"`
	Rect   *struct {
		Width  json.RawMessage `json:"width"`
		Height json.RawMessage `json:"height"`
	} `json:"rect"`
}

func (c *Client) PaneLayout(params map[string]any) ([]LayoutPane, error) {
	return c.PaneLayoutContext(context.Background(), params)
}

func (c *Client) PaneLayoutContext(ctx context.Context, params map[string]any) ([]LayoutPane, error) {
	v, err := c.callContext(ctx, "pane.layout", params, defaultCallTimeout)
	if err != nil {
		return nil, err
	}
	return layoutPanes(v), nil
}

func layoutPanes(v json.RawMessage) []LayoutPane {
	out := []LayoutPane{}
	var env struct {
		Layout struct {
			Panes json.RawMessage `json:"panes"`
		} `json:"layout"`
	}
	if json.Unmarshal(v, &env) != nil {
		return out
	}
	var entries []json.RawMessage
	if json.Unmarshal(env.Layout.Panes, &entries) != nil {
		return out
	}
	for _, raw := range entries {
		var p rawLayoutPane
		if json.Unmarshal(raw, &p) != nil || p.PaneID == nil || p.Rect == nil {
			continue
		}
		w, okW := layoutDimension(p.Rect.Width)
		h, okH := layoutDimension(p.Rect.Height)
		if !okW || !okH {
			continue
		}
		out = append(out, LayoutPane{PaneID: *p.PaneID, Width: w, Height: h})
	}
	return out
}

func layoutDimension(raw json.RawMessage) (uint32, bool) {
	n, err := strconv.ParseUint(string(raw), 10, 64)
	if err != nil {
		return 0, false
	}
	return uint32(n), true
}

func (c *Client) PaneSize(paneID string) (LayoutPane, bool, error) {
	return c.PaneSizeContext(context.Background(), paneID)
}

func (c *Client) PaneSizeContext(ctx context.Context, paneID string) (LayoutPane, bool, error) {
	panes, err := c.PaneLayoutContext(ctx, map[string]any{"pane_id": paneID})
	if err != nil {
		return LayoutPane{}, false, err
	}
	for _, p := range panes {
		if p.PaneID == paneID {
			return p, true, nil
		}
	}
	return LayoutPane{}, false, nil
}
