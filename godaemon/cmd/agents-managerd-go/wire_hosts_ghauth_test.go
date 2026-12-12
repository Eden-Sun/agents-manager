package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/ghauth"
)

type ghWireExec struct{ ports.HostExecPort }

func (ghWireExec) PortMode() ports.Mode { return ports.ModeReplay }
func (ghWireExec) Exec(ctx context.Context, _ ports.HostFence, _ string, _ []byte) (ports.ExecResult, error) {
	if err := ctx.Err(); err != nil {
		return ports.ExecResult{}, err
	}
	return ports.ExecResult{Stdout: "AM_PATH /fake/gh\n"}, nil
}

func TestForgettingHostCancelsItsPendingGitHubLogin(t *testing.T) {
	c := hostsCore(t)
	runRecovery(t, c)
	clock := portstest.NewFakeClock(0)
	tasks := &portstest.FakeBgTasks{}
	httpFake := &portstest.FakeAPIHTTP{Handle: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"device_code":"fake-device","user_code":"FAKE-CODE","expires_in":120,"interval":5}`))}, nil
	}}
	svc, err := ghauth.New(ghauth.Deps{Hosts: c.hosts.auth, Exec: ghWireExec{}, HTTP: httpFake, Clock: clock, Tasks: tasks})
	if err != nil {
		t.Fatal(err)
	}
	c.hostSvc.github = svc
	mode := "device"
	if _, err := svc.Login(context.Background(), "gpu", &mode, nil); err != nil {
		t.Fatal(err)
	}
	clock.BlockUntilWaiters(1)
	defer func() { _, _ = svc.Cancel(context.Background(), "gpu"); tasks.Wait() }()
	before, err := svc.Status(context.Background(), "gpu")
	if err != nil || before["pending"] == nil {
		t.Fatalf("before=%v err=%v", before, err)
	}
	hostEvents{c}.ForgetHostObservations(context.Background(), "gpu")
	after, err := svc.Status(context.Background(), "gpu")
	if err != nil || after["pending"] != nil {
		t.Fatalf("after=%v err=%v", after, err)
	}
}
