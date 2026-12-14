package muse

import "encoding/json"

func TransformMetaMessagesRequest(body []byte) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	msgs, ok := req["messages"].([]any)
	if !ok {
		return body
	}
	tools, _ := req["tools"].([]any)
	known := map[string]bool{}
	for _, t := range tools {
		if m, ok := t.(map[string]any); ok {
			if name, ok := m["name"].(string); ok {
				known[name] = true
			}
		}
	}
	changed := false
	out := make([]any, 0, len(msgs))
	for _, raw := range msgs {
		msg, ok := raw.(map[string]any)
		if !ok {
			out = append(out, raw)
			continue
		}
		blocks, ok := msg["content"].([]any)
		if !ok {
			out = append(out, raw)
			continue
		}
		var kept []any
		for _, braw := range blocks {
			block, ok := braw.(map[string]any)
			if !ok || block["type"] != "tool_addition" {
				kept = append(kept, braw)
				continue
			}
			changed = true
			def := toolAdditionDefinition(block)
			if def != nil {
				if name, _ := def["name"].(string); name != "" && !known[name] {
					tools = append(tools, def)
					known[name] = true
				}
				continue
			}
			kept = append(kept, map[string]any{
				"type": "text",
				"text": "[tool added: " + toolAdditionName(block) + "]",
			})
		}
		if changed && len(kept) == 0 {
			continue
		}
		if changed {
			msg["content"] = kept
		}
		out = append(out, msg)
	}
	if !changed {
		return body
	}
	req["messages"] = out
	if len(tools) > 0 {
		req["tools"] = tools
	}
	rebodies, err := json.Marshal(req)
	if err != nil {
		return body
	}
	return rebodies
}

func toolAdditionName(block map[string]any) string {
	tool, _ := block["tool"].(map[string]any)
	def, _ := tool["definition"].(map[string]any)
	if def != nil {
		if name, ok := def["name"].(string); ok && name != "" {
			return name
		}
	}
	if name, ok := tool["name"].(string); ok {
		return name
	}
	return "tool"
}

func toolAdditionDefinition(block map[string]any) map[string]any {
	tool, _ := block["tool"].(map[string]any)
	if tool == nil {
		return nil
	}
	def, _ := tool["definition"].(map[string]any)
	if def == nil {
		return nil
	}
	if _, ok := def["input_schema"]; !ok {
		return nil
	}
	if _, ok := def["name"].(string); !ok {
		return nil
	}
	return def
}
