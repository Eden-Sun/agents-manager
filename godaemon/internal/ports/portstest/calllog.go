package portstest

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type CallEntry struct {
	Seq    uint64
	Port   string
	Method string
	Detail map[string]any
}

type CallLog struct {
	mu      sync.Mutex
	seq     atomic.Uint64
	entries []CallEntry
}

func NewCallLog() *CallLog {
	return &CallLog{}
}

func (l *CallLog) Record(port, method string, detail map[string]any) uint64 {
	if l == nil {
		return 0
	}
	n := l.seq.Add(1)
	var cp map[string]any
	if len(detail) > 0 {
		cp = make(map[string]any, len(detail))
		for k, v := range detail {
			cp[k] = v
		}
	}
	l.mu.Lock()
	l.entries = append(l.entries, CallEntry{
		Seq:    n,
		Port:   port,
		Method: method,
		Detail: cp,
	})
	l.mu.Unlock()
	return n
}

func (l *CallLog) Snapshot() []CallEntry {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]CallEntry, len(l.entries))
	for i, e := range l.entries {
		var cp map[string]any
		if len(e.Detail) > 0 {
			cp = make(map[string]any, len(e.Detail))
			for k, v := range e.Detail {
				cp[k] = v
			}
		}
		out[i] = CallEntry{Seq: e.Seq, Port: e.Port, Method: e.Method, Detail: cp}
	}
	return out
}

func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	return nil
}
