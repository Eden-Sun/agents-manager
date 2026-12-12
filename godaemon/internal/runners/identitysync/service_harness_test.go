package identitysync

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const helperOKReply = `{"backup_path": null, "results": [{"name": "cc4", "status": "created", "reason": null, "created_dirs": []}]}`

type fakeSyncExec struct {
	mu           sync.Mutex
	probe        string
	helper       string
	helperRC     int
	helperStderr string
	probeRC      int
	onProbe      func()
	onHelper     func()
	cmds         []string
	stdins       [][]byte
	helperRun    int
}

func (f *fakeSyncExec) PortMode() ports.Mode { return ports.ModeReplay }

func (f *fakeSyncExec) Exec(ctx context.Context, _ ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	f.mu.Lock()
	f.cmds = append(f.cmds, cmd)
	f.stdins = append(f.stdins, append([]byte(nil), stdin...))
	f.mu.Unlock()
	if strings.Contains(cmd, "python3 -I") {
		f.mu.Lock()
		f.helperRun++
		f.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return ports.ExecResult{}, err
		}
		if f.onHelper != nil {
			f.onHelper()
		}
		return ports.ExecResult{Stdout: f.helper, ExitCode: f.helperRC, Stderr: f.helperStderr}, nil
	}
	if f.onProbe != nil {
		f.onProbe()
	}
	return ports.ExecResult{Stdout: f.probe, ExitCode: f.probeRC}, nil
}

func (f *fakeSyncExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, os.FileMode) error {
	return errors.New("not used")
}

func (f *fakeSyncExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("not used")
}

func (f *fakeSyncExec) helperCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.helperRun
}

func (f *fakeSyncExec) allOutput() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	for i := range f.cmds {
		b.WriteString(f.cmds[i])
		b.WriteString("\n")
		b.Write(f.stdins[i])
		b.WriteString("\n")
	}
	return b.String()
}

type fakeSyncHosts struct {
	fenceGen   uint64
	resolveGen uint64
}

func (f *fakeSyncHosts) Names() []string { return []string{"m4p"} }

func (f *fakeSyncHosts) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host, Generation: f.fenceGen}, nil
}

func (f *fakeSyncHosts) Resolve(host ports.HostID) (hostexec.HostEntry, bool) {
	return hostexec.HostEntry{Cfg: hosts.HostCfg{Name: host, SSH: "m4p-ssh"}, Generation: f.resolveGen}, true
}

type fakeSyncConfig struct{ identities []config.IdentityCfg }

func (f fakeSyncConfig) Get() (config.Config, error) {
	return config.Config{Identities: f.identities}, nil
}

type fakeSyncProjection struct{}

func (fakeSyncProjection) UpdateAndProject(_ context.Context, f func(cfg *config.Config) error) error {
	return f(&config.Config{})
}

type syncRig struct {
	svc  *Service
	exec *fakeSyncExec
	home string
}

func newSyncRig(t *testing.T, rc string, exec *fakeSyncExec, h *fakeSyncHosts) syncRig {
	t.Helper()
	home := t.TempDir()
	if rc != "" {
		if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte(rc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if exec.probe == "" {
		exec.probe = syncProbe("")
	}
	if exec.helper == "" {
		exec.helper = helperOKReply
	}
	if h == nil {
		h = &fakeSyncHosts{}
	}
	env := map[string]string{"HOME": home, "SHELL": "/bin/bash"}
	svc, err := New(Deps{
		Config:       fakeSyncConfig{},
		Projection:   fakeSyncProjection{},
		Hosts:        h,
		Exec:         exec,
		Tools:        tools.NewCache(),
		ForgetModels: func(string) {},
		Emit:         func(context.Context, string, map[string]any) {},
		HostChanged:  func(context.Context, ports.HostFence) {},
		SpawnDetect:  func(string) {},
		LocalEnv:     func(k string) string { return env[k] },
	})
	if err != nil {
		t.Fatal(err)
	}
	return syncRig{svc: svc, exec: exec, home: home}
}

func syncProbe(aliases string) string {
	return "AM_SYNC home /home/remote" + "\nAM_SYNC shell bash\n" + aliases + "AM_SYNC end\n"
}

func planJSON(t *testing.T, doc map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
