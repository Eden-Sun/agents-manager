package tools

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type shellExec struct {
	*portstest.FakeHostExecPort
	shell string
	path  string
	home  string
}

func newShellExec(t *testing.T, shell, path, home string) *shellExec {
	t.Helper()
	return &shellExec{FakeHostExecPort: portstest.NewFakeHostExecPort(portstest.NewCallLog()), shell: shell, path: path, home: home}
}

func (e *shellExec) Exec(ctx context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	c := exec.CommandContext(ctx, "/bin/sh", "-c", cmd)
	c.Env = []string{"SHELL=" + e.shell, "PATH=" + e.path, "HOME=" + e.home}
	var stdout, stderr strings.Builder
	c.Stdout = &stdout
	c.Stderr = &stderr
	err := c.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return ports.ExecResult{}, err
		}
		code = ee.ExitCode()
	}
	return ports.ExecResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: code}, nil
}

func runSh(t *testing.T, script string) {
	t.Helper()
	out, err := exec.Command("/bin/sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("sh failed: %v\n%s", err, out)
	}
}

func writeExec(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

type fakeAuth struct {
	current    bool
	claimable  bool
	home       string
	homeErr    error
	homeCalled int
}

func (a *fakeAuth) PortMode() ports.Mode { return ports.ModeReplay }

func (a *fakeAuth) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host, Generation: 1, Ticket: 1}, nil
}

func (a *fakeAuth) IsCurrent(_ context.Context, _ ports.HostFence) (bool, error) {
	return a.current, nil
}

func (a *fakeAuth) ClaimPublish(_ context.Context, _ ports.HostFence) (bool, error) {
	return a.claimable, nil
}

func (a *fakeAuth) Home(_ context.Context, _ ports.HostFence) (string, error) {
	a.homeCalled++
	return a.home, a.homeErr
}

func strp(s string) *string { return &s }

func boolp(b bool) *bool { return &b }

func eqStr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func eqBool(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func fence(host string) ports.HostFence {
	return ports.HostFence{HostID: host, Generation: 1}
}
