package shadow

import (
	"context"
	"fmt"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type ReplayLLMEntry struct {
	Kind     string
	Response ports.JudgeResponse
	Err      error
}

type ReplayLLM struct {
	mu     sync.Mutex
	byKind map[string][]ReplayLLMEntry
	fifo   []ReplayLLMEntry
	calls  []ports.JudgeRequest
}

var _ ports.JudgeLLM = (*ReplayLLM)(nil)

func NewReplayLLM(entries ...ReplayLLMEntry) *ReplayLLM {
	l := &ReplayLLM{byKind: make(map[string][]ReplayLLMEntry)}
	for _, e := range entries {
		if e.Kind != "" {
			l.byKind[e.Kind] = append(l.byKind[e.Kind], e)
		} else {
			l.fifo = append(l.fifo, e)
		}
	}
	return l
}

func (l *ReplayLLM) PortMode() ports.Mode { return ports.ModeReplay }

func (l *ReplayLLM) Enqueue(entries ...ReplayLLMEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range entries {
		if e.Kind != "" {
			l.byKind[e.Kind] = append(l.byKind[e.Kind], e)
		} else {
			l.fifo = append(l.fifo, e)
		}
	}
}

func (l *ReplayLLM) Calls() []ports.JudgeRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]ports.JudgeRequest, len(l.calls))
	copy(out, l.calls)
	return out
}

func (l *ReplayLLM) Evaluate(ctx context.Context, req ports.JudgeRequest) (ports.JudgeResponse, error) {
	if err := ctx.Err(); err != nil {
		return ports.JudgeResponse{}, ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, req)
	if q := l.byKind[req.Kind]; len(q) > 0 {
		e := q[0]
		l.byKind[req.Kind] = q[1:]
		return e.Response, e.Err
	}
	if len(l.fifo) > 0 {
		e := l.fifo[0]
		l.fifo = l.fifo[1:]
		return e.Response, e.Err
	}
	return ports.JudgeResponse{}, ports.NewPortError(ports.PortUnavailable, fmt.Sprintf("no recorded LLM response for kind %q", req.Kind))
}
