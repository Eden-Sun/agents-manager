package paneidentity

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type procEnvExec struct {
	ports.HostExecPort
	run func(context.Context, ports.HostFence, string) (ports.ExecResult, error)
}

func (e procEnvExec) Exec(ctx context.Context, fence ports.HostFence, command string, _ []byte) (ports.ExecResult, error) {
	return e.run(ctx, fence, command)
}

func TestLiveProcessEnvironmentUsesTheSelectedHostAndBoundsTheRead(t *testing.T) {
	for _, host := range []string{"local", "example-remote"} {
		t.Run(host, func(t *testing.T) {
			fence := ports.HostFence{HostID: host, Generation: 7}
			calls := 0
			p := LiveProcEnv{Hosts: &fakeHosts{fence: &fence}, Connected: func(h string) bool { return h == host }, Exec: procEnvExec{run: func(ctx context.Context, got ports.HostFence, cmd string) (ports.ExecResult, error) {
				calls++
				deadline, hasDeadline := ctx.Deadline()
				if limit, ok := ports.ExecOutputLimit(ctx); !ok || limit != processEnvMaxBytes || !hasDeadline || time.Until(deadline) > processEnvTimeout {
					t.Error("process read must carry output and time bounds")
				}
				if got != fence || cmd != PsCmd(17) {
					t.Errorf("wrong fence or process command: %v %q", got, cmd)
				}
				return ports.ExecResult{Stdout: " 17 s0 S 0:00 claude CLAUDE_CONFIG_DIR=/test/account ENV_VAR=fake-test-value"}, nil
			}}}
			env, ok, err := p.ReadEnv(context.Background(), host, 17)
			if err != nil || !ok || env["CLAUDE_CONFIG_DIR"] != "/test/account" || calls != 1 {
				t.Fatal("the environment must be parsed from one host read", ok, err, calls)
			}
			if _, ok := (RuntimeProcEnv{Port: p}).EnvOf(context.Background(), host, 1<<32+17); ok || calls != 1 {
				t.Fatal("an out-of-range PID must never alias another process")
			}
		})
	}
}

func TestLiveProcessEnvironmentRefusesUnreadableOutputWithoutLeakingIt(t *testing.T) {
	const secret = "FAKE_PROC_ENV_TEST_SECRET"
	for _, tc := range []struct {
		name    string
		result  ports.ExecResult
		execErr error
		wantErr bool
	}{
		{"truncated", ports.ExecResult{Stdout: "KEY=" + secret, StdoutTruncated: true}, nil, true},
		{"oversize", ports.ExecResult{Stdout: "KEY=" + secret + strings.Repeat("x", processEnvMaxBytes)}, nil, true},
		{"exec error", ports.ExecResult{Stderr: secret}, errors.New(secret), true},
		{"missing process", ports.ExecResult{Stdout: "KEY=" + secret, ExitCode: 1}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := LiveProcEnv{Hosts: &fakeHosts{fence: &ports.HostFence{HostID: "local"}}, Exec: procEnvExec{run: func(context.Context, ports.HostFence, string) (ports.ExecResult, error) {
				return tc.result, tc.execErr
			}}}
			env, ok, err := p.ReadEnv(context.Background(), "local", 17)
			if env != nil || ok || (err != nil) != tc.wantErr || err != nil && strings.Contains(err.Error(), secret) {
				t.Fatal("the process read must fail without exposing output", ok, err != nil)
			}
		})
	}
}

func TestLiveProcessEnvironmentSkipsDisconnectedRemoteAndCanceledReads(t *testing.T) {
	p := LiveProcEnv{Hosts: &fakeHosts{fence: &ports.HostFence{HostID: "example-remote"}}, Connected: func(string) bool { return false }, Exec: procEnvExec{run: func(context.Context, ports.HostFence, string) (ports.ExecResult, error) {
		t.Fatal("no host process should start")
		return ports.ExecResult{}, nil
	}}}
	if _, ok, err := p.ReadEnv(context.Background(), "example-remote", 17); ok || err != nil {
		t.Fatal(ok, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := p.ReadEnv(ctx, "local", 17); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
