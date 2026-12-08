package spawnhints

import (
	"encoding/json"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func paneIDFrom(v any) (string, bool) {
	o, _ := v.(map[string]any)
	var holder string
	switch id, _ := o["id"].(string); id {
	case "cli:pane:split":
		holder = "pane"
	case "cli:agent:start":
		holder = "agent"
	default:
		return "", false
	}
	result, _ := o["result"].(map[string]any)
	inner, _ := result[holder].(map[string]any)
	pane, ok := inner["pane_id"].(string)
	return pane, ok
}

type collector struct {
	ids  []string
	seen map[string]bool
}

func (c *collector) add(v any) {
	if id, ok := paneIDFrom(v); ok && !c.seen[id] {
		c.seen[id] = true
		c.ids = append(c.ids, id)
	}
}

func (c *collector) scan(output string) {
	stream := json.NewDecoder(strings.NewReader(output))
	for {
		var raw json.RawMessage
		if stream.Decode(&raw) != nil {
			break
		}
		v, err := serdejson.DecodeAny(string(raw))
		if err != nil {
			break
		}
		c.add(v)
	}
	for _, line := range strings.Split(output, "\n") {
		if v, err := serdejson.DecodeAny(strings.TrimSpace(line)); err == nil {
			c.add(v)
		}
	}
}

func ExtractPaneIDs(payload any) []string {
	p, _ := payload.(map[string]any)
	if name, _ := p["tool_name"].(string); name != "Bash" {
		return nil
	}
	var outputs []string
	if s, ok := p["tool_response"].(string); ok {
		outputs = append(outputs, s)
	}
	if response, ok := p["tool_response"].(map[string]any); ok {
		for _, key := range []string{"stdout", "stderr"} {
			if s, ok := response[key].(string); ok {
				outputs = append(outputs, s)
			}
		}
	}
	c := collector{seen: map[string]bool{}}
	for _, output := range outputs {
		c.scan(output)
	}
	return c.ids
}
