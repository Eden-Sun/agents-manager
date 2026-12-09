package runner

import (
	"sort"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type stateWire struct {
	Messages         []core.Message  `json:"messages"`
	Responses        []core.Response `json:"responses"`
	APIPending       bool            `json:"api_pending"`
	ToolPending      *string         `json:"tool_pending"`
	CompletedToolIDs []string        `json:"completed_tool_ids"`
	System           *string         `json:"system,omitempty"`
	V                *uint64         `json:"v,omitempty"`
	Provider         *string         `json:"provider,omitempty"`
}

func wireOf(s *core.State) stateWire {
	w := stateWire{
		Messages:         s.Messages,
		Responses:        s.Responses,
		APIPending:       s.APIPending,
		ToolPending:      s.ToolPending,
		CompletedToolIDs: make([]string, 0, len(s.CompletedToolIDs)),
		System:           s.System,
		V:                s.V,
		Provider:         s.Provider,
	}
	if w.Messages == nil {
		w.Messages = []core.Message{}
	}
	if w.Responses == nil {
		w.Responses = []core.Response{}
	}
	for id := range s.CompletedToolIDs {
		w.CompletedToolIDs = append(w.CompletedToolIDs, id)
	}
	sort.Strings(w.CompletedToolIDs)
	return w
}

func EncodeState(s *core.State) (map[string]any, error) {
	raw, err := serdejson.MarshalSortedString(wireOf(s))
	if err != nil {
		return nil, err
	}
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		return nil, err
	}
	return v.(map[string]any), nil
}

func DecodeState(value map[string]any) (core.State, error) {
	raw, err := serdejson.MarshalSortedString(value)
	if err != nil {
		return core.State{}, err
	}
	var w stateWire
	if err := serdejson.UnmarshalStringWithOptions(raw, &w, serdejson.UnmarshalOptions{DenyUnknownFields: true}); err != nil {
		return core.State{}, err
	}
	ids := make(map[string]struct{}, len(w.CompletedToolIDs))
	for _, id := range w.CompletedToolIDs {
		ids[id] = struct{}{}
	}
	return core.State{
		Messages:         w.Messages,
		Responses:        w.Responses,
		APIPending:       w.APIPending,
		ToolPending:      w.ToolPending,
		CompletedToolIDs: ids,
		System:           w.System,
		V:                w.V,
		Provider:         w.Provider,
	}, nil
}

func CloneState(s *core.State) core.State {
	out := core.State{
		APIPending:  s.APIPending,
		ToolPending: clonePtr(s.ToolPending),
		System:      clonePtr(s.System),
		V:           clonePtr(s.V),
		Provider:    clonePtr(s.Provider),
	}
	if s.Messages != nil {
		out.Messages = make([]core.Message, len(s.Messages))
		for i, m := range s.Messages {
			out.Messages[i] = core.Message{Role: m.Role, Content: deepCopy(m.Content)}
		}
	}
	if s.Responses != nil {
		out.Responses = make([]core.Response, len(s.Responses))
		for i, r := range s.Responses {
			out.Responses[i] = CloneResponse(r)
		}
	}
	if s.CompletedToolIDs != nil {
		out.CompletedToolIDs = make(map[string]struct{}, len(s.CompletedToolIDs))
		for id := range s.CompletedToolIDs {
			out.CompletedToolIDs[id] = struct{}{}
		}
	}
	return out
}

func CloneResponse(r core.Response) core.Response {
	out := core.Response{ID: r.ID, Model: r.Model, StopReason: r.StopReason, Usage: deepCopy(r.Usage)}
	if r.Content != nil {
		out.Content = make([]any, len(r.Content))
		for i, c := range r.Content {
			out.Content[i] = deepCopy(c)
		}
	}
	return out
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func deepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = deepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopy(e)
		}
		return out
	default:
		return v
	}
}

func sameJSON(a, b any) bool {
	x, err := serdejson.MarshalSorted(a)
	if err != nil {
		return false
	}
	y, err := serdejson.MarshalSorted(b)
	if err != nil {
		return false
	}
	return string(x) == string(y)
}
