package cacheclock

import (
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type KeepWarmWindows interface {
	WindowOpen(runID string) bool
	EchoOpen(runID string) bool
	RetainRuns(active []string)
}

type Clock struct {
	kw         KeepWarmWindows
	mu         sync.Mutex
	statusline map[string]string
	received   map[string]string
	pc         *promptcache.Store
}

func New(kw KeepWarmWindows, clock ports.Clock) *Clock {
	if kw == nil {
		panic("cacheclock: KeepWarmWindows 不能是 nil")
	}
	return &Clock{kw: kw, statusline: map[string]string{}, received: map[string]string{}, pc: promptcache.New(clock)}
}

func (c *Clock) OnStatusline(runID string, old, next *string, at string) bool {
	if t, ok := rstime.ParseRFC3339(at); ok && next != nil {
		c.pc.FeedStatusline(runID, *next, t.Instant)
	}
	if c.kw.WindowOpen(runID) || c.kw.EchoOpen(runID) {
		return false
	}
	oldFP, ok := apiFingerprintOf(old)
	if !ok {
		return false
	}
	newFP, ok := apiFingerprintOf(next)
	if !ok || oldFP == newFP {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.statusline[runID] = at
	return true
}

func (c *Clock) StatuslineAt(runID string) *string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strPtr(c.statusline, runID)
}

func (c *Clock) OnStatuslineReceived(runID, at string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.received[runID] = at
}

func (c *Clock) StatuslineReceivedAt(runID string) *string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strPtr(c.received, runID)
}

func (c *Clock) OnAgyTranscript(runID, at string) {
	n, ok := rstime.ParseRFC3339(at)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, has := c.statusline[runID]; has {
		if o, ok := rstime.ParseRFC3339(old); ok && n.Compare(o) <= 0 {
			return
		}
	}
	c.statusline[runID] = n.ISOMillis()
}

func (c *Clock) RetainRuns(active []string) {
	c.pc.RetainRuns(active)
	c.kw.RetainRuns(active)
	keep := make(map[string]struct{}, len(active))
	for _, id := range active {
		keep[id] = struct{}{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	retainKeys(c.statusline, keep)
	retainKeys(c.received, keep)
}

func strPtr(m map[string]string, k string) *string {
	v, ok := m[k]
	if !ok {
		return nil
	}
	return &v
}

func retainKeys(m map[string]string, keep map[string]struct{}) {
	for k := range m {
		if _, ok := keep[k]; !ok {
			delete(m, k)
		}
	}
}

func apiFingerprintOf(statusJSON *string) (string, bool) {
	if statusJSON == nil {
		return "", false
	}
	return apiFingerprint(*statusJSON)
}

func apiFingerprint(statusJSON string) (string, bool) {
	v, err := serdejson.DecodeAny(statusJSON)
	if err != nil {
		return "", false
	}
	parts := []any{
		pointer(v, "cost", "total_api_duration_ms"),
		pointer(v, "context_window", "total_input_tokens"),
		pointer(v, "context_window", "total_output_tokens"),
		pointer(v, "context_window", "current_usage"),
	}
	allNull := true
	for _, p := range parts {
		if p != nil {
			allNull = false
			break
		}
	}
	if allNull {
		return "", false
	}
	b, err := serdejson.MarshalSortedString(parts)
	if err != nil {
		return "", false
	}
	return b, true
}

func pointer(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}
