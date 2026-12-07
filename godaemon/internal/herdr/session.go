package herdr

import "encoding/json"

func (c *Client) SessionSnapshot() (json.RawMessage, error) {
	v, err := c.Call("session.snapshot", map[string]any{})
	if err != nil {
		return nil, err
	}
	return objectField(v, "snapshot", "session.snapshot")
}
