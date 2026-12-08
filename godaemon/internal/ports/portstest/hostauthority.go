package portstest

import (
	"context"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type FakeHostAuthority struct {
	mu        sync.Mutex
	log       *CallLog
	live      map[ports.HostID]uint64
	published map[ports.HostID]uint64
	tickets   map[ports.HostID]uint64
	homes     map[ports.HostID]string
	err       error
}

func NewFakeHostAuthority(log *CallLog) *FakeHostAuthority {
	return &FakeHostAuthority{
		log:       log,
		live:      make(map[ports.HostID]uint64),
		published: make(map[ports.HostID]uint64),
		tickets:   make(map[ports.HostID]uint64),
		homes:     make(map[ports.HostID]string),
	}
}

func (h *FakeHostAuthority) PortMode() ports.Mode { return ports.ModeReplay }

func (h *FakeHostAuthority) SetLive(host ports.HostID, generation uint64) {
	h.mu.Lock()
	h.live[host] = generation
	h.mu.Unlock()
}

func (h *FakeHostAuthority) Retire(host ports.HostID) {
	h.mu.Lock()
	delete(h.live, host)
	delete(h.tickets, host)
	delete(h.published, host)
	h.mu.Unlock()
}

func (h *FakeHostAuthority) SetHome(host ports.HostID, home string) {
	h.mu.Lock()
	h.homes[host] = home
	h.mu.Unlock()
}

func (h *FakeHostAuthority) SetErr(err error) {
	h.mu.Lock()
	h.err = err
	h.mu.Unlock()
}

func (h *FakeHostAuthority) Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return nil, h.err
	}
	gen, ok := h.live[host]
	if !ok {
		return nil, nil
	}
	h.tickets[host]++
	h.log.Record("host_authority", "fence", map[string]any{"host": host, "ticket": h.tickets[host]})
	return &ports.HostFence{HostID: host, Generation: gen, Ticket: h.tickets[host]}, nil
}

func (h *FakeHostAuthority) IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return false, h.err
	}
	gen, ok := h.live[fence.HostID]
	current := ok && gen == fence.Generation
	h.log.Record("host_authority", "is_current", map[string]any{"host": fence.HostID, "generation": fence.Generation, "current": current})
	return current, nil
}

func (h *FakeHostAuthority) ClaimPublish(ctx context.Context, fence ports.HostFence) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return false, h.err
	}
	if h.published[fence.HostID] >= fence.Ticket {
		return false, nil
	}
	h.published[fence.HostID] = fence.Ticket
	h.log.Record("host_authority", "claim_publish", map[string]any{"host": fence.HostID, "ticket": fence.Ticket})
	return true, nil
}

func (h *FakeHostAuthority) Home(ctx context.Context, fence ports.HostFence) (string, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return "", h.err
	}
	home, ok := h.homes[fence.HostID]
	if !ok {
		return "", ports.NewPortError(ports.PortUnavailable, "remote HOME for host `"+fence.HostID+"` is unreadable")
	}
	h.log.Record("host_authority", "home", map[string]any{"host": fence.HostID})
	return home, nil
}
