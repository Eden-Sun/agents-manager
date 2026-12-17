package releasetriage_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
)

func fakeGh(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"gh-ok $*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestHostExecGhUsesLiveLocalGeneration(t *testing.T) {
	var gen atomic.Uint64
	gen.Store(16777216)
	exec := hostexec.New(hostexec.Config{Local: localfs.New(), CurrentLocalGeneration: gen.Load})
	g := releasetriage.HostExecGh{Exec: exec, Fence: func(context.Context) (ports.HostFence, error) {
		return ports.HostFence{HostID: hosts.LocalHost, Generation: gen.Load()}, nil
	}}
	bin := fakeGh(t)
	out, err := g.Run(context.Background(), bin, []string{"issue", "create"})
	if err != nil || strings.TrimSpace(out) != "gh-ok issue create" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	gen.Add(1)
	out, err = g.Run(context.Background(), bin, []string{"issue", "list"})
	if err != nil || strings.TrimSpace(out) != "gh-ok issue list" {
		t.Fatalf("after generation bump: out=%q err=%v", out, err)
	}
}

func TestHostExecGhFenceFailureIsReported(t *testing.T) {
	exec := hostexec.New(hostexec.Config{Local: localfs.New(), CurrentLocalGeneration: func() uint64 { return 16777216 }})
	ran := filepath.Join(t.TempDir(), "ran")
	bin := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ntouch "+ran+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := releasetriage.HostExecGh{Exec: exec, Fence: func(context.Context) (ports.HostFence, error) {
		return ports.HostFence{}, errors.New("local host is not connected")
	}}
	_, err := g.Run(context.Background(), bin, []string{"issue", "create"})
	if err == nil || !strings.Contains(err.Error(), "local host is not connected") {
		t.Fatalf("err=%v", err)
	}
	if _, statErr := os.Stat(ran); statErr == nil {
		t.Fatal("gh ran without a resolved fence")
	}
	_, err = releasetriage.HostExecGh{Exec: exec}.Run(context.Background(), bin, []string{"issue", "create"})
	if err == nil || !releasetriage.Unavailable(err) {
		t.Fatalf("nil resolver: err=%v", err)
	}
}
