package tools

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestProbeExecRemotePathAndLocalAreExact(t *testing.T) {
	for _, tc := range []struct {
		name, host, path string
		gen              uint64
	}{
		{"remote path", "remote", "/opt/fake/bin", 3},
		{"empty remote path", "remote", "", 3},
		{"local ignores configured path", "local", "/opt/fake/bin", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := portstest.NewCallLog()
			under := portstest.NewFakeHostExecPort(log)
			calls := 0
			exec := RemotePathExec{HostExecPort: under, Resolve: func(host ports.HostID) (hostexec.HostEntry, bool) {
				calls++
				return hostexec.HostEntry{Cfg: hosts.HostCfg{RemotePath: tc.path}, Generation: tc.gen}, true
			}}
			_, err := exec.Exec(context.Background(), ports.HostFence{HostID: tc.host, Generation: tc.gen}, "original script", nil)
			if err != nil {
				t.Fatal(err)
			}
			want := "original script"
			if tc.host != "local" {
				want = hosts.RemotePathPrefix(tc.path) + want
			}
			got := log.Snapshot()
			if len(got) != 1 || got[0].Detail["cmd"] != want {
				t.Fatalf("calls=%v want=%q", got, want)
			}
			if tc.host == "local" && calls != 0 {
				t.Fatalf("local resolved remote path %d times", calls)
			}
		})
	}
}
