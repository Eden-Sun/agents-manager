package quota

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type m23ObservedLocks struct {
	inner ProbeLocks
	calls chan string
}

func (l *m23ObservedLocks) Lock(key string) func() {
	l.calls <- key
	return l.inner.Lock(key)
}

type m23BlockedProbe struct {
	entered  chan struct{}
	release  chan struct{}
	active   atomic.Int32
	overlaps atomic.Int32
}

func (p *m23BlockedProbe) IdentityProbe(ctx context.Context, _ string, _ ports.HostFence, _, _ string, _ qm.IdentityCfg) ([]KeyedQuota, error) {
	if p.active.Add(1) != 1 {
		p.overlaps.Add(1)
	}
	defer p.active.Add(-1)
	p.entered <- struct{}{}
	select {
	case <-p.release:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestAgyRefreshesOnOneHostDoNotProbeConcurrently(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	locks := &m23ObservedLocks{inner: f.d.Locks, calls: make(chan string, 2)}
	probe := &m23BlockedProbe{entered: make(chan struct{}, 2), release: make(chan struct{})}
	f.d.Locks = locks
	f.d.Probes = probe
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{}, 2)
	start := func() { go func() { defer func() { done <- struct{}{} }(); f.d.RefreshFenced(ctx, "local") }() }
	wait := func(ch <-chan string) string {
		t.Helper()
		select {
		case value := <-ch:
			return value
		case <-ctx.Done():
			t.Fatal("timed out waiting for a refresh to reach the lock")
			return ""
		}
	}
	start()
	if got := wait(locks.calls); got != "local#agy" {
		t.Fatalf("first lock = %q", got)
	}
	select {
	case <-probe.entered:
	case <-ctx.Done():
		t.Fatal("first probe did not start")
	}
	start()
	if got := wait(locks.calls); got != "local#agy" {
		t.Fatalf("second lock = %q", got)
	}
	close(probe.release)
	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("refresh did not finish")
		}
	}
	if got := probe.overlaps.Load(); got != 0 {
		t.Fatalf("concurrent probes = %d", got)
	}
}

func TestAgyLoggedOutIdentityOnlyClearsItsOwnQuota(t *testing.T) {
	yes, no := true, false
	f := newAgyFixture(t, &yes)
	f.tools["local"].Identities["fake-a"] = tools.IdentityInfo{Name: "fake-a", Kind: "agy", LoggedIn: &no}
	f.d.Identities = func(context.Context, string) []tools.Identity {
		return []tools.Identity{{Name: "fake-a", Kind: "agy", Env: map[string]string{"HOME": "/fake/a"}}}
	}
	for _, key := range []string{"agy:fake-a", "agy:fake-b", "agy"} {
		f.store.set[key] = qm.Quota{}
	}
	f.d.RefreshIdentities(context.Background(), "local")
	if _, ok := f.store.Get("agy:fake-a"); ok {
		t.Fatal("logged-out identity quota remains")
	}
	for _, key := range []string{"agy:fake-b", "agy"} {
		if _, ok := f.store.Get(key); !ok {
			t.Fatalf("unrelated quota %q was removed", key)
		}
	}
}
