package remotecargo

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *lockedBuf) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}

type routeStarter struct {
	rsync   []fakeStarter
	calls   []command
	onRsync func()
}

func (r *routeStarter) Start(c command) (process, error) {
	r.calls = append(r.calls, c)
	if c.Name == "rsync" || c.Name == "sshpass" {
		if len(r.rsync) == 0 {
			panic("unexpected rsync call")
		}
		if r.onRsync != nil {
			r.onRsync()
		}
		f := r.rsync[0]
		r.rsync = r.rsync[1:]
		return f.Start(c)
	}
	return osStarter{}.Start(c)
}

func (r *routeStarter) rsyncCalls() []command {
	var out []command
	for _, c := range r.calls {
		if c.Name == "rsync" {
			out = append(out, c)
		}
	}
	return out
}

func rsyncOK() fakeStarter { return fakeStarter{} }

func rsyncFail(code int, stderr string) fakeStarter {
	return fakeStarter{code: code, stderr: stderr}
}

type syncFixture struct {
	cwd   string
	lease string
	dir   string
	env   execEnv
	rs    *routeStarter
	buf   *lockedBuf
}

func newSyncFixture(t *testing.T, cargoToml string, rsync ...fakeStarter) *syncFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(base, "src")
	lease := filepath.Join(base, "lease")
	for _, d := range []string{cwd, lease} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cwd, "Cargo.toml"), []byte(cargoToml), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cwd, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "app", "lib.rs"), []byte("fn a() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rs := &routeStarter{rsync: rsync}
	rs.onRsync = func() {
		if err := mirrorTree(cwd, lease); err != nil {
			t.Fatal(err)
		}
	}
	buf := &lockedBuf{}
	return &syncFixture{
		cwd:   cwd,
		lease: lease,
		dir:   lease,
		rs:    rs,
		buf:   buf,
		env: execEnv{
			starter: rs,
			rsync:   "rsync",
			stderr:  buf,
			stdout:  buf,
			pause:   0,
		},
	}
}

func (f *syncFixture) remote() remoteCfg {
	return remoteCfg{Host: "local", RemoteRoot: "x"}
}

func (f *syncFixture) sync() error {
	return syncSource(f.env, f.remote(), f.cwd, f.dir)
}

const plainCargo = "[workspace]\nmembers = []\n"

func TestSyncFirstRunWritesManifestAndTouchesWorkspace(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t, plainCargo, rsyncOK())
	if err := f.sync(); err != nil {
		t.Fatalf("sync: %v\n%s", err, f.buf)
	}
	if !strings.Contains(f.buf.String(), "full-workspace touch fallback: missing successful baseline") {
		t.Fatalf("first sync must report the missing baseline:\n%s", f.buf)
	}
	raw, err := os.ReadFile(remoteManifestPath(f.dir))
	if err != nil {
		t.Fatalf("manifest not written: %v", err)
	}
	got, ok := decodeSourceManifest(raw)
	if !ok {
		t.Fatal("written manifest must decode")
	}
	exclusions, _ := rsyncExclusions(f.cwd)
	want, _ := scanSourceManifest(f.cwd, exclusions)
	if !got.equal(want) {
		t.Fatal("written manifest must match the source snapshot")
	}
	cmds := f.rs.rsyncCalls()
	if len(cmds) != 1 || !slicesHas(cmds[0].Args, "--checksum") || !slicesHas(cmds[0].Args, "--delete") {
		t.Fatalf("rsync calls = %+v", cmds)
	}
}

func TestSyncUnchangedSourceNeedsNoTouch(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t, plainCargo, rsyncOK(), rsyncOK())
	if err := f.sync(); err != nil {
		t.Fatal(err)
	}
	f.buf.Reset()
	if err := f.sync(); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if strings.Contains(f.buf.String(), "touch") {
		t.Fatalf("unchanged source must not touch anything:\n%s", f.buf)
	}
}

func TestSyncTouchesOnlyChangedRegularFile(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t, plainCargo, rsyncOK(), rsyncOK())
	if err := f.sync(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.cwd, "app", "lib.rs"), []byte("fn b() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.buf.Reset()
	if err := f.sync(); err != nil {
		t.Fatalf("second sync: %v\n%s", err, f.buf)
	}
	out := f.buf.String()
	if !strings.Contains(out, "targeted touch (2 paths; safe regular-file changes (1))") &&
		!strings.Contains(out, "targeted touch (1 paths; safe regular-file changes (1))") {
		t.Fatalf("expected a targeted touch of the changed file:\n%s", out)
	}
	if got, _ := os.ReadFile(filepath.Join(f.lease, "app", "lib.rs")); string(got) != "fn b() {}\n" {
		t.Fatalf("mirrored file = %q", got)
	}
}

func TestSyncRetriesWhenSourceVanishesUnderRsync(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t, plainCargo, rsyncFail(24, ""), rsyncOK())
	if err := f.sync(); err != nil {
		t.Fatalf("sync: %v\n%s", err, f.buf)
	}
	if n := len(f.rs.rsync); n != 0 {
		t.Fatalf("fake queue was not consumed: %d left", n)
	}
	if !strings.Contains(f.buf.String(), "重新同步（第 2 次，共 3 次）") {
		t.Fatalf("retry message missing:\n%s", f.buf)
	}
}

func TestSyncGivesUpAfterThreeChangingAttempts(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t, plainCargo,
		rsyncFail(23, "rsync: No such file or directory"),
		rsyncFail(24, ""),
		rsyncFail(23, "vanished"),
	)
	err := f.sync()
	if err == nil || !strings.Contains(err.Error(), "一直被改動") {
		t.Fatalf("err = %v", err)
	}
}

func TestSyncPermissionErrorIsNotRetried(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t, plainCargo, rsyncFail(23, "rsync: send_files: permission denied"))
	err := f.sync()
	if err == nil || !strings.Contains(err.Error(), "rsync failed with exit 23") {
		t.Fatalf("err = %v", err)
	}
	if n := len(f.rs.rsyncCalls()); n != 1 {
		t.Fatalf("rsync calls = %d, want 1", n)
	}
}

func TestSyncPrunesExplicitlyExcludedRemoteInputs(t *testing.T) {
	t.Parallel()
	cargo := "[workspace]\nmembers = []\n[workspace.metadata.agents-manager.remote-cargo]\nexclude = [\"/gen/out\"]\n"
	f := newSyncFixture(t, cargo, rsyncOK())
	stale := filepath.Join(f.lease, "gen", "out")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(f.lease, "gen", "keep")
	if err := os.MkdirAll(keep, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := f.sync(); err != nil {
		t.Fatalf("sync: %v\n%s", err, f.buf)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("excluded remote input must be removed, stat err = %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("sibling must survive: %v", err)
	}
	cmd := f.rs.rsyncCalls()[0]
	if !slicesHas(cmd.Args, "/gen/out") {
		t.Fatalf("rsync must receive --exclude /gen/out: %v", cmd.Args)
	}
}

func TestSyncRefusesSymlinkAncestorInPrune(t *testing.T) {
	t.Parallel()
	cargo := "[workspace]\nmembers = []\n[workspace.metadata.agents-manager.remote-cargo]\nexclude = [\"/gen/out\"]\n"
	f := newSyncFixture(t, cargo, rsyncOK())
	real := filepath.Join(f.lease, "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(f.lease, "gen")); err != nil {
		t.Fatal(err)
	}
	if err := f.sync(); err == nil {
		t.Fatal("a symlink ancestor of an excluded path must fail the sync")
	}
	if _, err := os.Stat(real); err != nil {
		t.Fatalf("symlink target must be untouched: %v", err)
	}
}

func TestSyncMissingRsyncIsAnError(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t, plainCargo)
	f.env.rsync = ""
	if err := f.sync(); err == nil || err.Error() != errNoRsync.Error() {
		t.Fatalf("err = %v", err)
	}
}

func TestSyncPasswordModesKeepSecretsOutOfArgv(t *testing.T) {
	t.Parallel()
	r := remoteCfg{Host: "10.0.0.9", User: "bot", SSHPort: 22}
	e := execEnv{rsync: "rsync", auth: sshAuth{Mode: passwordSshpass, Password: "hunter2"}}
	c := rsyncCommand(e, r, []string{".git", "/target"}, "/src/", "bot@10.0.0.9:/lease/")
	if c.Name != "sshpass" || !slicesHas(c.Args, "rsync") || !slicesHas(c.Args, "-e") {
		t.Fatalf("sshpass command = %+v", c)
	}
	if !slicesHas(c.Env, "SSHPASS=hunter2") || strings.Contains(strings.Join(c.Args, " "), "hunter2") {
		t.Fatalf("password must travel in the environment only: %+v", c)
	}
	if !strings.Contains(strings.Join(c.Args, " "), "BatchMode=no") {
		t.Fatalf("password auth must allow prompts: %v", c.Args)
	}
	k := rsyncCommand(execEnv{rsync: "rsync", auth: sshAuth{Mode: passwordNone}}, remoteCfg{Host: "h", User: "u", SSHPort: 2222, IdentityFile: "/k"}, nil, "/s/", "u@h:/d/")
	if k.Name != "rsync" || !strings.Contains(strings.Join(k.Args, " "), "BatchMode=yes") || !strings.Contains(strings.Join(k.Args, " "), "-p 2222") {
		t.Fatalf("key auth command = %+v", k)
	}
}

func mirrorTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		if isExcludedSourcePath(rel, []string{".git", "/target", "/.claude"}) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(out, raw, 0o644)
	})
}

func TestWaitSyncRetryHonoursStop(t *testing.T) {
	t.Parallel()
	buf := &bytes.Buffer{}
	e := execEnv{stderr: buf, pause: time.Hour, stop: func() error { return stoppedError{reason: "stop"} }}
	if err := waitSyncRetry(e, 1); err == nil || err.Error() != "stop" {
		t.Fatalf("err = %v", err)
	}
}

func slicesHas(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
