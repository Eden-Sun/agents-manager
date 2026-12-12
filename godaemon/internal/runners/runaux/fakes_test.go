package runaux

import (
	"context"
	"io"
	"io/fs"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type fakeHosts struct {
	names  []string
	remote map[string]string
	stale  map[string]bool
}

func (h *fakeHosts) RemotePath(_ context.Context, fence ports.HostFence) (string, bool) {
	if h.stale[fence.HostID] {
		return "", false
	}
	return h.remote[fence.HostID], true
}

func (h *fakeHosts) Fence(_ context.Context, host string) (ports.HostFence, bool) {
	for _, n := range h.names {
		if n == host {
			return ports.HostFence{HostID: host, Generation: 1}, true
		}
	}
	return ports.HostFence{}, false
}

func (h *fakeHosts) IsCurrent(_ context.Context, _ ports.HostFence) bool { return true }

func (h *fakeHosts) Names(_ context.Context) []string { return append([]string(nil), h.names...) }

type fakeTools struct {
	cached     map[string]string
	identities map[string]IdentityRef
	home       string
}

func (t *fakeTools) CachedPath(_ context.Context, host, kind string) (string, bool) {
	p, ok := t.cached[host+"/"+kind]
	return p, ok
}

func (t *fakeTools) Identity(_ context.Context, host, name string) (IdentityRef, bool) {
	idn, ok := t.identities[host+"/"+name]
	return idn, ok
}

func (t *fakeTools) HostHome(_ context.Context, _ string) (string, error) { return t.home, nil }

type fakePrefs struct {
	disabledKinds map[string]bool
}

func (p *fakePrefs) KindDisabled(_ context.Context, host, kind string) bool {
	return p.disabledKinds[host+"/"+kind]
}

func (p *fakePrefs) IdentityDisabled(_ context.Context, _, _, _ string) bool { return false }

type fakeExec struct {
	mu      sync.Mutex
	routes  []execRoute
	scripts []string
}

type execRoute struct {
	contains string
	out      string
	exit     int
}

func (e *fakeExec) Exec(_ context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.scripts = append(e.scripts, cmd)
	for _, r := range e.routes {
		if strings.Contains(cmd, r.contains) {
			return ports.ExecResult{Stdout: r.out, ExitCode: r.exit}, nil
		}
	}
	return ports.ExecResult{}, nil
}

func (e *fakeExec) PortMode() ports.Mode { return ports.ModeReplay }

type fakeBg struct{}

func (fakeBg) PortMode() ports.Mode { return ports.ModeReplay }

func (fakeBg) Go(ctx context.Context, _ string, fn func(context.Context)) {
	go fn(ctx)
}

func (fakeBg) Wait() {}

type fakeStdio struct {
	lines []string
}

func (s *fakeStdio) Spawn(_ context.Context, _ ports.StdioSpec) (ports.StdioProcess, error) {
	return &fakeProc{lines: s.lines}, nil
}

func (s *fakeStdio) PortMode() ports.Mode { return ports.ModeReplay }

type fakeProc struct {
	lines []string
	wrote []string
}

func (p *fakeProc) WriteLine(_ context.Context, line []byte) error {
	p.wrote = append(p.wrote, string(line))
	return nil
}

func (p *fakeProc) ReadLine(_ context.Context) ([]byte, error) {
	if len(p.lines) == 0 {
		return nil, errEOF
	}
	l := p.lines[0]
	p.lines = p.lines[1:]
	return []byte(l), nil
}

func (p *fakeProc) Close() error { return nil }

type testRig struct {
	models *Models
	exec   *fakeExec
	tools  *fakeTools
	clock  *portstest.FakeClock
	dir    string
	cache  *ModelsCache
	stdio  *fakeStdio
	hosts  *fakeHosts
	prefs  *fakePrefs
}

func newRig(t *testing.T) *testRig {
	t.Helper()
	clock := portstest.NewFakeClock(1_000_000)
	dir := t.TempDir()
	r := &testRig{
		exec:  &fakeExec{},
		tools: &fakeTools{cached: map[string]string{}, identities: map[string]IdentityRef{}, home: "/home/u"},
		clock: clock,
		dir:   dir,
		cache: NewModelsCache(clock),
		stdio: &fakeStdio{},
		hosts: &fakeHosts{names: []string{"local", "m4p"}},
		prefs: &fakePrefs{disabledKinds: map[string]bool{}},
	}
	r.models = NewModels(ModelsDeps{
		Cache:   r.cache,
		Files:   localfs.New(),
		Exec:    r.exec,
		Spawn:   r.stdio,
		Hosts:   r.hosts,
		Tools:   r.tools,
		Prefs:   r.prefs,
		DataDir: dir,
	})
	return r
}

var errEOF = io.EOF

func (e *fakeExec) WritePrivateFile(_ context.Context, _ ports.HostFence, _ string, _ []byte, _ fs.FileMode) error {
	return nil
}

func (e *fakeExec) ReadFile(_ context.Context, _ ports.HostFence, _ string, _ int64) ([]byte, error) {
	return nil, io.EOF
}
