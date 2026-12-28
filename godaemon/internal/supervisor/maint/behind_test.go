package maint

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func resetBehindCache(t *testing.T) {
	t.Helper()
	reset := func() {
		behind.mu.Lock()
		behind.set = false
		behind.mu.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

func TestCodeCommitsReadsCodeCommitsNotTotalBehind(t *testing.T) {
	resetBehindCache(t)
	probes := portstest.NewFakeHostProbes(portstest.NewCallLog())
	probes.SetDeployBehind(ports.DeployBehindInfo{Behind: 10, CodeCommits: 1})
	d := Deps{Probes: probes}
	if got := d.codeCommits(context.Background()); got != 1 {
		t.Fatalf("codeCommits = %d, want 1", got)
	}
	if BehindEscalates(d.codeCommits(context.Background())) {
		t.Fatal("ten docs-only commits behind must not escalate")
	}
}

func TestCodeCommitsEscalatesAtThreshold(t *testing.T) {
	resetBehindCache(t)
	probes := portstest.NewFakeHostProbes(portstest.NewCallLog())
	probes.SetDeployBehind(ports.DeployBehindInfo{Behind: 3, CodeCommits: 3})
	d := Deps{Probes: probes}
	if !BehindEscalates(d.codeCommits(context.Background())) {
		t.Fatal("three code commits behind must escalate")
	}
}

type failingBehind struct{ *portstest.FakeHostProbes }

func (failingBehind) DeployBehind(context.Context) (ports.DeployBehindInfo, error) {
	return ports.DeployBehindInfo{Behind: 9, CodeCommits: 9}, errors.New("deploy status unavailable")
}

func TestCodeCommitsUnknownCountsAsZeroAndDoesNotEscalate(t *testing.T) {
	resetBehindCache(t)
	d := Deps{Probes: failingBehind{portstest.NewFakeHostProbes(portstest.NewCallLog())}}
	if got := d.codeCommits(context.Background()); got != 0 || BehindEscalates(got) {
		t.Fatalf("an unreadable deploy status must count as 0 and not escalate, got %d", got)
	}
}

func TestFailedProbeDoesNotCacheZero(t *testing.T) {
	resetBehindCache(t)
	probes := portstest.NewFakeHostProbes(portstest.NewCallLog())
	d := Deps{Probes: failingBehind{probes}}
	if got := d.codeCommits(context.Background()); got != 0 {
		t.Fatal(got)
	}
	d.Probes = probes
	probes.SetDeployBehind(ports.DeployBehindInfo{CodeCommits: 3})
	if got := d.codeCommits(context.Background()); got != 3 {
		t.Fatalf("retry got %d commits", got)
	}
	probes.SetDeployBehind(ports.DeployBehindInfo{CodeCommits: 4})
	if got := d.codeCommits(context.Background()); got != 3 {
		t.Fatalf("cached %d commits", got)
	}
}

type blockedBehind struct {
	*portstest.FakeHostProbes
	entered chan struct{}
	release chan struct{}
}

func (p blockedBehind) DeployBehind(ctx context.Context) (ports.DeployBehindInfo, error) {
	select {
	case p.entered <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return ports.DeployBehindInfo{}, ctx.Err()
	case <-p.release:
		return ports.DeployBehindInfo{CodeCommits: 1}, nil
	}
}

func TestAcquireReleasesLocksDuringProbe(t *testing.T) {
	resetBehindCache(t)
	s := shadowStore(t, "")
	d := deps(s)
	p := blockedBehind{portstest.NewFakeHostProbes(portstest.NewCallLog()), make(chan struct{}, 1), make(chan struct{})}
	d.Probes = p
	req := acquireReq("rebuild", "ops", approvedAgo(t, s, "ops", "rebuild", 0))
	done := make(chan error, 1)
	go func() { _, err := d.Acquire(context.Background(), req); done <- err }()
	defer func() {
		close(p.release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-p.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("probe never entered")
	}
	for name, lock := range map[string]*sync.Mutex{"supervisor": &supervisorLock, "cache": &behind.mu} {
		if !lock.TryLock() {
			t.Errorf("%s lock held during probe", name)
		} else {
			lock.Unlock()
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	returned := make(chan uint64, 1)
	go func() { returned <- d.codeCommits(ctx) }()
	select {
	case got := <-returned:
		if got != 0 {
			t.Errorf("cancelled caller got %d", got)
		}
	case <-time.After(time.Second):
		t.Error("cancelled caller blocked by probe")
	}
}

func TestAcquireRechecksApprovalAfterProbe(t *testing.T) {
	s := shadowStore(t, "")
	d := deps(s)
	id := approvedAgo(t, s, "ops", "rebuild", 0)
	d.CodeCommits = func(ctx context.Context) uint64 {
		if _, err := store.DecideApprovalFrom(ctx, s, id, "approved", "revoked", "AGM", nil, nil); err != nil {
			t.Fatal(err)
		}
		return 3
	}
	_, err := d.Acquire(context.Background(), acquireReq("rebuild", "ops", id))
	if got := conflictReason(t, err); got != "approval_revoked" {
		t.Fatalf("reason %q", got)
	}
}
