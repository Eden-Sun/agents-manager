package quota

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type ProbeHerdr interface {
	WorkspaceCreate(cwd, label string, env any) (herdr.WorkspaceInfo, herdr.PaneInfo, error)
	WorkspaceClose(workspaceID string) error
	AgentStart(name, kind, paneID string, args []string, timeoutMS uint64) (herdr.AgentInfo, error)
	PaneGet(paneID string) (*herdr.PaneInfo, error)
	PaneSendText(paneID, text string) error
	PaneSendKeys(paneID string, keys []string) error
	PaneRead(paneID, source string, lines uint32) (herdr.PaneRead, error)
}

type Backoff struct {
	mu    sync.Mutex
	until map[string]time.Time
	now   func() time.Time
}

func NewBackoff(now func() time.Time) *Backoff {
	return &Backoff{until: map[string]time.Time{}, now: now}
}

func (b *Backoff) CoolingDown(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, ok := b.until[key]
	if !ok {
		return false
	}
	if t.After(b.now()) {
		return true
	}
	delete(b.until, key)
	return false
}

func (b *Backoff) Park(key string, d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.until[key] = b.now().Add(d)
}

func (b *Backoff) ForgetHost(host string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k := range b.until {
		if host == qm.LocalHost {
			if !strings.Contains(k, "/") {
				delete(b.until, k)
			}
			continue
		}
		if rest, ok := strings.CutPrefix(k, host); ok && strings.HasPrefix(rest, "/") {
			delete(b.until, k)
		}
	}
}

type HostProbeLocks struct {
	mu    sync.Mutex
	hosts map[string]*sync.Mutex
}

func NewHostProbeLocks() *HostProbeLocks {
	return &HostProbeLocks{hosts: map[string]*sync.Mutex{}}
}

func (p *HostProbeLocks) Lock(host string) func() {
	p.mu.Lock()
	m, ok := p.hosts[host]
	if !ok {
		m = &sync.Mutex{}
		p.hosts[host] = m
	}
	p.mu.Unlock()
	m.Lock()
	return m.Unlock
}

func herdrCode(err error) string {
	var h *herdr.HerdrError
	if errors.As(err, &h) {
		return h.Code
	}
	return ""
}

func PaneBusy(err error) bool { return herdrCode(err) == "agent_pane_busy" }

func NameLost(err error) bool { return herdrCode(err) == "agent_name_not_found" }

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
