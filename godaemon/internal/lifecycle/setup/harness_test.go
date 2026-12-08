package setup

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type testFS struct{ *localfs.FS }

func (testFS) MkdirAll(_ context.Context, path string, perm fs.FileMode) error {
	return os.MkdirAll(path, perm)
}

type fakeHosts struct {
	homes   map[string]string
	paths   map[string]string
	urls    map[string]string
	stale   bool
	homeErr error
}

func (h *fakeHosts) Lookup(_ context.Context, name string) (Host, bool) {
	if _, ok := h.homes[name]; !ok {
		return Host{}, false
	}
	return Host{Name: name, Fence: ports.HostFence{HostID: ports.HostID(name), Generation: 1}, RemotePath: h.paths[name]}, true
}

func (h *fakeHosts) Home(_ context.Context, f ports.HostFence) (string, error) {
	if h.homeErr != nil && string(f.HostID) != localHost {
		return "", h.homeErr
	}
	return h.homes[string(f.HostID)], nil
}

func (h *fakeHosts) IsCurrent(context.Context, ports.HostFence) (bool, error) { return !h.stale, nil }

func (h *fakeHosts) DaemonURL(_ context.Context, f ports.HostFence, _ uint16) (string, bool) {
	u, ok := h.urls[string(f.HostID)]
	return u, ok
}

type scriptExec struct {
	*portstest.FakeHostExecPort
	handler func(host, cmd string, stdin []byte) (ports.ExecResult, error)
	calls   []string
}

func (e *scriptExec) Exec(_ context.Context, f ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	script := cmd
	if cmd == "/bin/sh -s" {
		script = string(stdin)
	}
	e.calls = append(e.calls, script)
	return e.handler(string(f.HostID), cmd, stdin)
}

func replies(f func(script string) (string, error)) func(string, string, []byte) (ports.ExecResult, error) {
	return func(_, cmd string, stdin []byte) (ports.ExecResult, error) {
		if cmd == "/bin/sh -s" {
			cmd = string(stdin)
		}
		out, err := f(cmd)
		return ports.ExecResult{Stdout: out}, err
	}
}

func shellRun(env ...string) func(string, string, []byte) (ports.ExecResult, error) {
	return func(_, cmd string, stdin []byte) (ports.ExecResult, error) {
		c := exec.Command("/bin/sh", "-c", cmd)
		c.Env = append(os.Environ(), env...)
		c.Stdin = bytes.NewReader(stdin)
		var out, errOut bytes.Buffer
		c.Stdout, c.Stderr = &out, &errOut
		err := c.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return ports.ExecResult{ExitCode: exit.ExitCode(), Stdout: out.String(), Stderr: errOut.String()}, nil
		}
		return ports.ExecResult{Stdout: out.String(), Stderr: errOut.String()}, err
	}
}

type fakeConfig struct {
	agents   AgentsConfig
	stopHook bool
}

func (c *fakeConfig) Agents(context.Context) AgentsConfig { return c.agents }
func (c *fakeConfig) CodexStopHook(context.Context) bool  { return c.stopHook }
func (c *fakeConfig) Path() string                        { return "/cfg/config.toml" }

type fakeCodex struct {
	log          []string
	trusted      bool
	installErr   error
	reconcileErr error
	kept         bool
}

func (c *fakeCodex) note(s ...string) { c.log = append(c.log, strings.Join(s, " ")) }
func (c *fakeCodex) LockHome(_ context.Context, host, home string) (func(), error) {
	c.note("lock", host, home)
	return func() { c.note("unlock", host) }, nil
}
func (c *fakeCodex) ObserveLocal(_ context.Context, home string) { c.note("observe", home) }
func (c *fakeCodex) InstallLocal(_ context.Context, home string) (bool, error) {
	c.note("install", home)
	return c.trusted, c.installErr
}
func (c *fakeCodex) ReconcileLocal(_ context.Context, _ string, keep bool) error {
	c.note("reconcile", map[bool]string{true: "keep", false: "drop"}[keep])
	return c.reconcileErr
}
func (c *fakeCodex) ObserveRemote(_ context.Context, _ ports.HostFence, home, root string) {
	c.note("observe-remote", home, root)
}
func (c *fakeCodex) InstallRemote(_ context.Context, _ ports.HostFence, home, _ string) (bool, error) {
	c.note("install-remote", home)
	return c.trusted, c.installErr
}
func (c *fakeCodex) ReconcileRemote(_ context.Context, _ ports.HostFence, home, command string, keep bool) (bool, error) {
	c.note("reconcile-remote", home, command, map[bool]string{true: "keep", false: "drop"}[keep])
	return c.kept, c.reconcileErr
}

type fakeCLIHooks struct {
	grokErr, agyErr error
	merge           func(existing *string, dispatcher, guard string) string
	log             []string
}

func (h *fakeCLIHooks) InstallLocalGrok(context.Context, map[string]string) error {
	h.log = append(h.log, "grok")
	return h.grokErr
}
func (h *fakeCLIHooks) InstallLocalAgy(context.Context) error {
	h.log = append(h.log, "agy")
	return h.agyErr
}
func (h *fakeCLIHooks) InstallRemoteAgy(context.Context, ports.HostFence, *string) error {
	h.log = append(h.log, "agy-remote")
	return h.agyErr
}
func (h *fakeCLIHooks) MergeRemoteGrok(existing *string, dispatcher, guard string) string {
	if h.merge != nil {
		return h.merge(existing, dispatcher, guard)
	}
	return "{}"
}

type fakeGuard struct{ started []string }

func (fakeGuard) Script() string { return "#!/bin/sh\nexit 0\n" }
func (fakeGuard) Signature(db.Bot, RemoteHookPaths, string) (string, string, bool) {
	return "guard.sig", "sig-1", true
}
func (g *fakeGuard) NoteStarted(_ context.Context, _ ports.HostFence, _ RemoteHookPaths, bot db.Bot, _ string) {
	g.started = append(g.started, bot.Kind)
}

type fakeShare struct{ written map[string][]byte }

func (fakeShare) CageSettings(s map[string]any, ws string, _ map[string]string) { s["caged"] = ws }
func (s *fakeShare) WriteRemotePrivateFile(_ context.Context, _ ports.HostFence, dir, name string, data []byte) error {
	s.written[dir+"/"+name] = data
	return nil
}

type fakeInbox struct {
	keys     map[string]bool
	payloads []map[string]any
}

func (i *fakeInbox) PushOpsAlert(_ context.Context, key, _ string, payload map[string]any) (bool, error) {
	if i.keys[key] {
		return false, nil
	}
	i.keys[key] = true
	i.payloads = append(i.payloads, payload)
	return true, nil
}

type harness struct {
	Deps
	dir    string
	home   string
	hosts  *fakeHosts
	exec   *scriptExec
	cfg    *fakeConfig
	codex  *fakeCodex
	cli    *fakeCLIHooks
	guard  *fakeGuard
	share  *fakeShare
	inbox  *fakeInbox
	events *portstest.FakeEventSink
}

const testSeed = `
INSERT INTO projects (id,path,label,host,workspace_id,created_at) VALUES ('p','/repo','proj','local','ws-1','t0');
INSERT INTO projects (id,path,label,host,mode,created_at) VALUES ('x','/expert','expert','strict','expert','t0');
`

func newHarness(t *testing.T, seed string) *harness {
	t.Helper()
	_, conn := testdb.Fresh(t, testSeed+seed)
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	h := &harness{
		dir: dir, home: home,
		hosts:  &fakeHosts{homes: map[string]string{localHost: home, "box": "/home/remote", "strict": "/home/remote"}, paths: map[string]string{}, urls: map[string]string{}},
		exec:   &scriptExec{FakeHostExecPort: portstest.NewFakeHostExecPort(nil), handler: replies(func(string) (string, error) { return "", errors.New("unexpected exec") })},
		cfg:    &fakeConfig{},
		codex:  &fakeCodex{},
		cli:    &fakeCLIHooks{},
		guard:  &fakeGuard{},
		share:  &fakeShare{written: map[string][]byte{}},
		inbox:  &fakeInbox{keys: map[string]bool{}},
		events: portstest.NewFakeEventSink(nil),
	}
	path := "/usr/bin:/bin"
	h.Deps = Deps{
		FS: testFS{localfs.New()}, Exec: h.exec, Hosts: h.hosts, Config: h.cfg, DB: conn,
		Clock: portstest.NewFakeClock(1_780_000_000_000), Events: h.events,
		Meta: portstest.NewFakeRuntimeMeta(filepath.Join(dir, "data")), DaemonPATH: &path,
		Identities: func(context.Context, string) []tools.Identity { return nil },
		InstallLocalShim: func(_ context.Context, botDir string, _ []string) (string, error) {
			return filepath.Join(botDir, "bin"), nil
		},
		RoleOverlayEnv: func(context.Context, db.Bot) (map[string]string, error) { return nil, nil },
		InterruptHook:  func(context.Context, string) bool { return false },
		Codex:          h.codex, Hooks: h.cli, Guard: h.guard, Share: h.share, Inbox: h.inbox,
	}
	return h
}

func ptr(s string) *string { return &s }

func testBot(kind string) db.Bot {
	return db.Bot{ID: "b", ProjectID: "p", Name: "n", Kind: kind, ArgsJSON: "[]", EnvJSON: "{}", InjectHooks: 1, AutoApprove: 1, HookToken: "t", ManagedBy: "user", ManagerUse: 1}
}

func localProject() db.Project {
	return db.Project{ID: "p", Label: "proj", Host: localHost, Path: "/repo"}
}

func boxProject() db.Project {
	return db.Project{ID: "p", Label: "proj", Host: "box", Path: "/repo"}
}

func modeOf(t *testing.T, path string) fs.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func write(t *testing.T, path, body string, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func contains(t *testing.T, s string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(s, w) {
			t.Errorf("missing %q in:\n%.600s", w, s)
		}
	}
}

func equal(t *testing.T, got, want any) {
	t.Helper()
	a, err := prettyJSON(got)
	if err != nil {
		t.Fatal(err)
	}
	b, err := prettyJSON(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Errorf("got  %s\nwant %s", a, b)
	}
}

type harnessBot struct {
	db.Bot
	shim *string
}
