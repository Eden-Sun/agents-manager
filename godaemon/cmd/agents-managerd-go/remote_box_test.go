//go:build unix

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const remoteBoxSSH = `#!/bin/sh
[ ! -e "$RB_DIR/down" ] || { echo 'ssh: connect to host: Connection refused' >&2; exit 255; }
while [ $# -gt 0 ] && [ "$1" != u@gpu ]; do shift; done
shift
cd "$RB_DIR/home" || exit 1
HOME="$RB_DIR/home" exec /bin/sh -c "$*"
`

const remoteBoxConfig = liveHostsConfig + `
[[identities]]
name = "ra"
kind = "claude"
host = "gpu"
[identities.env]
CLAUDE_CONFIG_DIR = "$HOME/.claude-ra"

[[identities]]
name = "rb"
kind = "claude"
host = "gpu"
[identities.env]
CLAUDE_CONFIG_DIR = "$HOME/.claude-rb"
`

type remoteBox struct {
	*core
	t       *testing.T
	dir     string
	home    string
	mu      sync.Mutex
	scripts []string
	edit    func(script string) string
}

type remoteBoxExec struct {
	ports.HostExecPort
	b *remoteBox
}

func (remoteBoxExec) PortMode() ports.Mode { return ports.ModeReplay }

func (e remoteBoxExec) Exec(ctx context.Context, fence ports.HostFence, script string, stdin []byte) (ports.ExecResult, error) {
	e.b.mu.Lock()
	e.b.scripts = append(e.b.scripts, script)
	edit := e.b.edit
	e.b.mu.Unlock()
	if edit != nil {
		script = edit(script)
	}
	return e.HostExecPort.Exec(ctx, fence, script, stdin)
}

func newRemoteBox(t *testing.T, extraConfig string) *remoteBox {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := &remoteBox{t: t, dir: dir, home: filepath.Join(dir, "home")}
	b.write("ssh", remoteBoxSSH)
	ssh := filepath.Join(dir, "ssh")
	if err := os.Chmod(ssh, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(b.home, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RB_DIR", dir)
	saved := domains
	t.Cleanup(func() { domains = saved })
	domains = append([]domain{{"remote_box_exec", func(c *core) error {
		c.rt.HostExec = remoteBoxExec{hostexec.New(hostexec.Config{Local: localfs.New(), SSHBinary: ssh,
			Resolve: func(host ports.HostID) (hostexec.HostEntry, bool) { return c.hosts.auth.Resolve(host) }}), b}
		return nil
	}}}, saved...)
	b.core = shadowCore(t, func(o *options) {
		if err := os.WriteFile(filepath.Join(o.dataDir, "config.toml"), []byte(remoteBoxConfig+extraConfig), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	b.hosts.auth.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "u@gpu", HerdrSession: "am-gpu"}})
	if home, err := b.hosts.auth.Home(context.Background(), b.fence()); err != nil || home != b.home {
		t.Fatalf("遠端 HOME 要經 ssh 讀到假主機的目錄：%q %v", home, err)
	}
	return b
}

func (b *remoteBox) fence() ports.HostFence {
	b.t.Helper()
	fence, err := b.hosts.auth.CurrentFence(context.Background(), "gpu")
	if err != nil || fence == nil {
		b.t.Fatalf("gpu fence：%v %v", fence, err)
	}
	return *fence
}

func (b *remoteBox) onScript(edit func(string) string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.edit, b.scripts = edit, nil
}

func (b *remoteBox) sent(match string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(slices.DeleteFunc(slices.Clone(b.scripts), func(s string) bool { return !strings.Contains(s, match) }))
}

func (b *remoteBox) write(rel, text string) string {
	b.t.Helper()
	path := filepath.Join(b.dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		b.t.Fatal(err)
	}
	return path
}

func (b *remoteBox) read(path string) string {
	b.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		b.t.Fatal(err)
	}
	return string(data)
}

func (b *remoteBox) json(path string) map[string]any {
	b.t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(b.read(path)), &out); err != nil {
		b.t.Fatalf("%s：%v", path, err)
	}
	return out
}

func (b *remoteBox) mode(path string) os.FileMode {
	b.t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		b.t.Fatal(err)
	}
	return info.Mode()
}

func (b *remoteBox) exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func (b *remoteBox) names(dir, match string) []string {
	b.t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		b.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.Contains(e.Name(), match) {
			out = append(out, e.Name())
		}
	}
	return out
}
