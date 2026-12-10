package maint

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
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
