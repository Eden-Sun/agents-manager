package admin

import (
	"context"
	"sync"
	"time"
)

const (
	HostShareSlots    = 4
	HostStreamReserve = 1
	HostDownloadSlots = HostShareSlots - HostStreamReserve

	TimeoutQuick      = 30 * time.Second
	TimeoutUpload     = 120 * time.Second
	TimeoutMaintain   = 60 * time.Second
	TimeoutStreamHead = 30 * time.Second
	TimeoutStreamIdle = 60 * time.Second
)

type Semaphore chan struct{}

type Permit struct {
	once sync.Once
	sem  Semaphore
}

func (p *Permit) Release() {
	if p == nil {
		return
	}
	p.once.Do(func() { <-p.sem })
}

func (s Semaphore) TryAcquire() (*Permit, bool) {
	select {
	case s <- struct{}{}:
		return &Permit{sem: s}, true
	default:
		return nil, false
	}
}

var (
	slotsMu       sync.Mutex
	hostSlots     = map[string]Semaphore{}
	downloadSlots = map[string]Semaphore{}
)

func slotFrom(m map[string]Semaphore, host string, n int) Semaphore {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	s, ok := m[host]
	if !ok {
		s = make(Semaphore, n)
		m[host] = s
	}
	return s
}

func HostSlot(host string) Semaphore { return slotFrom(hostSlots, host, HostShareSlots) }

func HostDownloadSlot(host string) Semaphore {
	return slotFrom(downloadSlots, host, HostDownloadSlots)
}

func AcquireSlot(ctx context.Context, host string, timeout time.Duration) (*Permit, error) {
	sem := HostSlot(host)
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case sem <- struct{}{}:
		return &Permit{sem: sem}, nil
	case <-t.C:
		return nil, ErrUnavailable
	case <-ctx.Done():
		return nil, ErrUnavailable
	}
}
