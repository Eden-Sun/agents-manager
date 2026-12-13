package herdr

import (
	"context"
	"encoding/json"
)

func (c *Client) SessionSnapshot() (json.RawMessage, error) {
	return c.SessionSnapshotContext(context.Background())
}

func (c *Client) SessionSnapshotContext(ctx context.Context) (json.RawMessage, error) {
	v, err := c.callContext(ctx, "session.snapshot", map[string]any{}, defaultCallTimeout)
	if err != nil {
		return nil, err
	}
	return objectField(v, "snapshot", "session.snapshot")
}
