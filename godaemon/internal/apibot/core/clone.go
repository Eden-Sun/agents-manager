package core

func CloneMessages(messages []Message) []Message {
	if messages == nil {
		return nil
	}
	out := make([]Message, len(messages))
	for i, m := range messages {
		out[i] = Message{Role: m.Role, Content: DeepCopy(m.Content)}
	}
	return out
}

func CloneResponse(r Response) Response {
	out := Response{ID: r.ID, Model: r.Model, StopReason: r.StopReason, Usage: DeepCopy(r.Usage)}
	if r.Content != nil {
		out.Content = make([]any, len(r.Content))
		for i, c := range r.Content {
			out.Content[i] = DeepCopy(c)
		}
	}
	return out
}

func DeepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = DeepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = DeepCopy(e)
		}
		return out
	default:
		return v
	}
}
