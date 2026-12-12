package herdrintegration

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type recordExec struct {
	ports.HostExecPort
	res  ports.ExecResult
	cmds []string
}

func (e *recordExec) Exec(_ context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	e.cmds = append(e.cmds, cmd)
	return e.res, nil
}

type recordAuth struct {
	remote map[string]hostexec.HostEntry
}

func (a recordAuth) CurrentFence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host, Generation: 1}, nil
}

func (a recordAuth) Resolve(host ports.HostID) (hostexec.HostEntry, bool) {
	e, ok := a.remote[host]
	return e, ok
}

func remoteAuth() recordAuth {
	return recordAuth{remote: map[string]hostexec.HostEntry{
		"box": {Cfg: hosts.HostCfg{Name: "box", SSH: "ssh-target", RemotePath: "/opt/am"}, Generation: 2},
	}}
}

func TestRealStatusReportsTheOutputOrTheReasonItFailed(t *testing.T) {
	const ok = "claude: current (v11) (/home/u/.claude/hooks/herdr-agent-state.sh)\n"
	cases := []struct {
		name    string
		host    string
		res     ports.ExecResult
		wantOut string
		wantErr string
	}{
		{"local status succeeds", hosts.LocalHost, ports.ExecResult{Stdout: ok}, ok, ""},
		{"local non-zero exit fails", hosts.LocalHost, ports.ExecResult{Stdout: "boom", ExitCode: 2}, "", "exit status: 2"},
		{"local without herdr fails", hosts.LocalHost, ports.ExecResult{Stdout: "AM_NO_HERDR\n"}, "", "這台找不到 herdr"},
		{"remote non-zero exit fails", "box", ports.ExecResult{Stderr: "no route", ExitCode: 2}, "", "exit status: 2"},
		{"remote without herdr fails", "box", ports.ExecResult{Stdout: "AM_NO_HERDR\n"}, "", "這台找不到 herdr"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ex := &recordExec{res: c.res}
			out, err := RealOps{Auth: remoteAuth(), Exec: ex}.Status(context.Background(), c.host)
			if c.wantErr == "" {
				if err != nil || out != c.wantOut {
					t.Fatalf("status = %q, %v; want %q", out, err, c.wantOut)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("status error = %v, want it to contain %q", err, c.wantErr)
			}
		})
	}
}

func TestThePatrolRunsOnlyIntegrationStatusAndCountsAFailureAsAFailure(t *testing.T) {
	ex := &recordExec{res: ports.ExecResult{Stdout: "claude: current (v11) (/c)\n"}}
	w := NewWatch()
	w.Sweep(context.Background(), RealOps{Auth: remoteAuth(), Exec: ex}, []Host{{Name: hosts.LocalHost, Connected: true}})
	if len(ex.cmds) != 1 || !strings.Contains(ex.cmds[0], "integration status") {
		t.Fatalf("patrol ran %q, want exactly one integration status", ex.cmds)
	}
	for _, cmd := range ex.cmds {
		if strings.Contains(cmd, "integration install") {
			t.Fatalf("patrol must never install: %q", cmd)
		}
	}
	if snapFor(t, w, hosts.LocalHost)["error"] != nil {
		t.Fatal("a successful patrol must not record an error")
	}

	failing := &recordExec{res: ports.ExecResult{Stderr: "herdr crashed", ExitCode: 1}}
	w2 := NewWatch()
	w2.Sweep(context.Background(), RealOps{Auth: remoteAuth(), Exec: failing}, []Host{{Name: hosts.LocalHost, Connected: true}})
	if snapFor(t, w2, hosts.LocalHost)["error"] == nil {
		t.Fatal("a non-zero exit during the patrol must be recorded as a failure")
	}
}
