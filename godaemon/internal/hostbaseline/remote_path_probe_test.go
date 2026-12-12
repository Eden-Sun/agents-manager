package hostbaseline

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type baselinePathAuthority struct {
	*fakeAuthority
	entry hostexec.HostEntry
}

func (a baselinePathAuthority) Resolve(ports.HostID) (hostexec.HostEntry, bool) { return a.entry, true }
func TestBaselineProbeAddsRemotePathExactlyOnce(t *testing.T) {
	fence := ports.HostFence{HostID: "remote", Generation: 3}
	auth := baselinePathAuthority{fakeAuthority: &fakeAuthority{fence: fence}, entry: hostexec.HostEntry{Cfg: hosts.HostCfg{RemotePath: "/opt/fake/bin"}, Generation: 3}}
	var got string
	exec := &fakeExec{respond: func(cmd string) ports.ExecResult { got = cmd; return ports.ExecResult{} }}
	svc := &Service{d: Deps{Auth: auth, Exec: exec}}
	p := &probeExec{HostExecPort: exec, s: svc}
	if _, err := p.Exec(context.Background(), fence, tools.ProbeSh, nil); err != nil {
		t.Fatal(err)
	}
	prefix := hosts.RemotePathPrefix("/opt/fake/bin")
	want := prefix + tools.ProbeSh + "\n" + baseline.BaselineSh()
	if got != want || strings.Count(got, prefix) != 1 {
		t.Fatalf("probe prefix count=%d, matches=%v", strings.Count(got, prefix), got == want)
	}
}
