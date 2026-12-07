package herdr

import (
	"encoding/json"
	"fmt"
)

type LayoutPane struct {
	PaneID string
	Width  uint32
	Height uint32
}

type rawLayoutPane struct {
	PaneID *string `json:"pane_id"`
	Rect   *struct {
		Width  *uint32 `json:"width"`
		Height *uint32 `json:"height"`
	} `json:"rect"`
}

func (c *Client) PaneLayout(params map[string]any) ([]LayoutPane, error) {
	v, err := c.Call("pane.layout", params)
	if err != nil {
		return nil, err
	}
	inner, err := objectField(v, "layout", "pane.layout")
	if err != nil {
		return nil, err
	}
	var l struct {
		Panes *[]rawLayoutPane `json:"panes"`
	}
	if err := json.Unmarshal(inner, &l); err != nil {
		return nil, err
	}
	if l.Panes == nil {
		return nil, fmt.Errorf("herdr pane.layout 的 layout 沒有 panes")
	}
	out := make([]LayoutPane, 0, len(*l.Panes))
	for _, p := range *l.Panes {
		if p.PaneID == nil || p.Rect == nil || p.Rect.Width == nil || p.Rect.Height == nil {
			return nil, fmt.Errorf("herdr pane.layout 的 pane 缺少 pane_id 或 rect.width/height")
		}
		out = append(out, LayoutPane{PaneID: *p.PaneID, Width: *p.Rect.Width, Height: *p.Rect.Height})
	}
	return out, nil
}

func (c *Client) PaneSize(paneID string) (LayoutPane, bool, error) {
	panes, err := c.PaneLayout(map[string]any{"pane_id": paneID})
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
