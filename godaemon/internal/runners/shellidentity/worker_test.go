//go:build unix

package shellidentity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type tempHome struct {
	t   *testing.T
	dir string
}

func newHome(t *testing.T) *tempHome {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed here")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return &tempHome{t: t, dir: dir}
}

func (h *tempHome) path(name string) string { return filepath.Join(h.dir, name) }

func (h *tempHome) write(name, text string) {
	h.t.Helper()
	p := h.path("." + name)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Chmod(p, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *tempHome) read(name string) string {
	h.t.Helper()
	b, err := os.ReadFile(h.path(name))
	if err != nil {
		h.t.Fatal(err)
	}
	return string(b)
}

func cleanEnv(extra ...string) []string {
	var out []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "HOME", "SHELL", "ZDOTDIR", "BASH_ENV", "ENV":
		default:
			out = append(out, kv)
		}
	}
	return append(out, extra...)
}

func pythonWorker(home, shell string, extraEnv []string, input []byte) ([]byte, error) {
	cmd := exec.Command("python3", "-c", hostWorker)
	cmd.Env = cleanEnv(append([]string{"HOME=" + home, "SHELL=" + shell}, extraEnv...)...)
	cmd.Stdin = bytes.NewReader(input)
	return cmd.Output()
}

func (h *tempHome) worker(shell string, zdot string, action string, more map[string]any) *workerReply {
	h.t.Helper()
	req := map[string]any{"action": action, "expected_home": h.dir}
	for k, v := range more {
		req[k] = v
	}
	input, _ := json.Marshal(req)
	var extra []string
	if zdot != "" {
		extra = []string{"ZDOTDIR=" + zdot}
	}
	out, err := pythonWorker(h.dir, shell, extra, input)
	if err != nil {
		h.t.Fatal(err)
	}
	var reply workerReply
	if err := json.Unmarshal(out, &reply); err != nil {
		h.t.Fatalf("%v: %s", err, out)
	}
	return &reply
}

func (h *tempHome) fakeZsh(failSyntax bool) string {
	h.t.Helper()
	bin := h.path("bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		h.t.Fatal(err)
	}
	body := "exit 0"
	if failSyntax {
		body = "echo PRIVATE_SYNTAX_ERROR >&2; exit 2"
	}
	shell := filepath.Join(bin, "zsh")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\nif [ \"$1\" = \"-n\" ]; then "+body+"; fi\nexit 0\n"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	return shell
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func staged(profile, original, replacement string) map[string]any {
	return map[string]any{"profile": profile, "expected_sha256": digest(original), "candidate": replacement}
}

func committing(profile, original, replacement, backup string) map[string]any {
	m := staged(profile, original, replacement)
	m["backup_path"], m["candidate_sha256"] = backup, digest(replacement)
	return m
}

func TestWorkerBackupAndConditionalRestoreUseOnlyTempHomeAndKeepBackup(t *testing.T) {
	home := newHome(t)
	original, replacement := "# fake rc\nalias cc0='claude --dangerously-skip-permissions'\n", "# fake rc\n"
	home.write("bashrc", original)
	if !home.worker("/bin/bash", "", "snapshot", nil).ok() {
		t.Fatal("snapshot")
	}
	prepared := home.worker("/bin/bash", "", "prepare", staged("bashrc", original, replacement))
	if !prepared.ok() || prepared.CandidateSHA256 == nil || *prepared.CandidateSHA256 != digest(replacement) {
		t.Fatalf("%+v", prepared)
	}
	backup := *prepared.BackupPath
	if home.read(".bashrc") != original {
		t.Fatal("prepare confirms a backup but does not edit the rc file")
	}
	if b, _ := os.ReadFile(backup); mode(t, backup) != 0o600 || string(b) != original || !strings.HasPrefix(backup, home.dir+"/.config/agents-manager/shell-alias-backups/bashrc-") {
		t.Fatalf("backup %s", backup)
	}
	commit := home.worker("/bin/bash", "", "commit", committing("bashrc", original, replacement, backup))
	if !commit.ok() || !commit.Replaced || home.read(".bashrc") != replacement {
		t.Fatalf("%+v", commit)
	}
	restored := home.worker("/bin/bash", "", "restore", map[string]any{"profile": "bashrc", "backup_path": backup, "candidate_sha256": digest(replacement)})
	if !restored.ok() || home.read(".bashrc") != original {
		t.Fatalf("%+v", restored)
	}
	if _, err := os.Stat(backup); err != nil {
		t.Fatal("a successful restore must retain the original backup")
	}
	st, _ := os.Stat(home.path(".bashrc"))
	if st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		t.Fatal("the restored file keeps its owner")
	}
}

func TestConditionalRestoreRefusesExternalTempFileEdit(t *testing.T) {
	home := newHome(t)
	original := "alias cc3='claude'\n"
	home.write("zshrc", original)
	shell := home.fakeZsh(false)
	prepared := home.worker(shell, "", "prepare", staged("zshrc", original, "# removed\n"))
	if !prepared.ok() {
		t.Fatalf("%+v", prepared)
	}
	backup := *prepared.BackupPath
	if !home.worker(shell, "", "commit", committing("zshrc", original, "# removed\n", backup)).ok() {
		t.Fatal("commit")
	}
	if err := os.WriteFile(home.path(".zshrc"), []byte("# external edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rollback := home.worker(shell, "", "restore", map[string]any{"profile": "zshrc", "backup_path": backup, "candidate_sha256": digest("# removed\n")})
	if rollback.ok() || rollback.reason("") != "restore_conflict" || home.read(".zshrc") != "# external edit\n" {
		t.Fatalf("%+v", rollback)
	}
	if _, err := os.Stat(backup); err != nil {
		t.Fatal("the backup stays")
	}
}

func xattr(t *testing.T, path string, remove bool) {
	t.Helper()
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		if remove {
			cmd = exec.Command("/usr/bin/xattr", "-d", "com.agm.test", path)
		} else {
			cmd = exec.Command("/usr/bin/xattr", "-w", "com.agm.test", "temp-test", path)
		}
	} else {
		script := "import os,sys; name='user.agm.test'; os.removexattr(sys.argv[1],name) if sys.argv[2]=='remove' else os.setxattr(sys.argv[1],name,b'temp-test')"
		op := "set"
		if remove {
			op = "remove"
		}
		cmd = exec.Command("python3", "-c", script, path, op)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		if strings.Contains(string(out), "Errno 95") || strings.Contains(string(out), "not supported") {
			t.Skipf("this filesystem has no user xattrs: %s", strings.TrimSpace(string(out)))
		}
		t.Fatalf("xattr: %v %s", err, out)
	}
}

func TestBackupDirectoryAndFileWithExtraMetadataAreRejected(t *testing.T) {
	home := newHome(t)
	original := "alias cc0='claude'\n"
	home.write("bashrc", original)
	directory := home.path(".config/agents-manager/shell-alias-backups")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{".config", ".config/agents-manager", ".config/agents-manager/shell-alias-backups"} {
		if err := os.Chmod(home.path(part), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	unsafeHome := newHome(t)
	unsafeHome.write("bashrc", original)
	xattr(t, unsafeHome.dir, false)
	if unsafeHome.worker("/bin/bash", "", "prepare", staged("bashrc", original, "# removed\n")).ok() {
		t.Fatal("HOME metadata must be checked before creating a backup")
	}
	if _, err := os.Stat(unsafeHome.path(".config")); err == nil {
		t.Fatal("nothing is created under an unsafe HOME")
	}
	xattr(t, directory, false)
	if home.worker("/bin/bash", "", "prepare", staged("bashrc", original, "# removed\n")).ok() {
		t.Fatal("metadata on the private directory must block backup confirmation")
	}
	xattr(t, directory, true)
	prepared := home.worker("/bin/bash", "", "prepare", staged("bashrc", original, "# removed\n"))
	if !prepared.ok() {
		t.Fatalf("%+v", prepared)
	}
	backup := *prepared.BackupPath
	xattr(t, backup, false)
	if home.worker("/bin/bash", "", "commit", committing("bashrc", original, "# removed\n", backup)).ok() {
		t.Fatal("metadata on the backup file must block reuse")
	}
	if st, err := os.Stat(backup); home.read(".bashrc") != original || err != nil || !st.Mode().IsRegular() {
		t.Fatal("the rc file and the backup are untouched")
	}
}

func TestNativeBashAndZshParseAndLoadOnlyTempRcBeforeAndAfterRemoval(t *testing.T) {
	ran := 0
	for _, c := range [][2]string{{"bash", "bashrc"}, {"zsh", "zshrc"}} {
		shell, profile := "/bin/"+c[0], c[1]
		if st, err := os.Stat(shell); err != nil || !st.Mode().IsRegular() {
			shell = "/usr/bin/" + c[0]
		}
		if _, err := os.Stat(shell); err != nil {
			continue
		}
		ran++
		home := newHome(t)
		original := "# temp only\nalias cc0='claude'\nalias ll='ls -alF'\n"
		home.write(profile, original)
		home.write("bash_profile", ". \"$HOME/.bashrc\"\n")
		load := func(name string) (string, bool) {
			args := []string{"--noprofile", "--norc", "-c"}
			if profile == "zshrc" {
				args = []string{"-dfc"}
			}
			cmd := exec.Command(shell, append(args, ". \"$HOME/."+profile+"\"; alias "+name)...)
			cmd.Env = cleanEnv("HOME=" + home.dir)
			out, err := cmd.Output()
			return string(out), err == nil
		}
		before, ok := load("cc0")
		if !ok {
			t.Fatalf("%s cannot load the alias", shell)
		}
		if body, found, err := parseProbe(before, "cc0", "local"); err != nil || !found || body != "claude" {
			t.Fatalf("%s: %q %v", shell, before, err)
		}
		s, lcErr := home.worker(shell, "", "snapshot", nil).snapshot("local", "cc0")
		if lcErr != nil {
			t.Fatal(lcErr)
		}
		cand, lcErr := sourceCandidate(s, "cc0", before, "local")
		if lcErr != nil {
			t.Fatal(lcErr)
		}
		prepared := home.worker(shell, "", "prepare", staged(profile, original, cand.Replacement))
		if !prepared.ok() {
			t.Fatalf("%+v", prepared)
		}
		backup := *prepared.BackupPath
		if committed := home.worker(shell, "", "commit", committing(profile, original, cand.Replacement, backup)); !committed.ok() {
			t.Fatalf("%s: %s", shell, committed.reason(""))
		}
		if _, ok := load("cc0"); ok {
			t.Fatal("the alias is gone")
		}
		if _, ok := load("ll"); !ok {
			t.Fatal("other aliases stay")
		}
		if b, _ := os.ReadFile(backup); string(b) != original {
			t.Fatal("the backup holds the original")
		}
	}
	if ran == 0 {
		t.Skip("neither bash nor zsh is installed here")
	}
}

func TestUnsafeTempHomeSourcesSymlinkHardlinkAndWritableFilesAreRejected(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink", "writable"} {
		home := newHome(t)
		home.write("bash_profile", ". \"$HOME/.bashrc\"\n")
		switch kind {
		case "symlink":
			if err := os.WriteFile(home.path(".bashrc-copy"), []byte("alias cc0='claude'\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(home.path(".bashrc-copy"), home.path(".bashrc")); err != nil {
				t.Fatal(err)
			}
		case "hardlink":
			home.write("bashrc-copy", "alias cc0='claude'\n")
			if err := os.Link(home.path(".bashrc-copy"), home.path(".bashrc")); err != nil {
				t.Fatal(err)
			}
		case "writable":
			home.write("bashrc", "alias cc0='claude'\n")
			if err := os.Chmod(home.path(".bashrc"), 0o666); err != nil {
				t.Fatal(err)
			}
		}
		s, lcErr := home.worker("/bin/bash", "", "snapshot", nil).snapshot("local", "cc0")
		if lcErr != nil {
			t.Fatal(lcErr)
		}
		if _, lcErr := sourceCandidate(s, "cc0", "alias cc0='claude'\n", "local"); lcErr == nil {
			t.Fatalf("%s source must fail closed", kind)
		}
	}
}

func TestZdotdirMismatchIsRejectedBeforeBackupOrRcWrite(t *testing.T) {
	home, other := newHome(t), newHome(t)
	shell := home.fakeZsh(false)
	original := "alias cc0='claude'\n"
	home.write("zshrc", original)
	reply := home.worker(shell, other.dir, "prepare", staged("zshrc", original, "# removed\n"))
	if reply.ok() || reply.reason("") != "unsupported_zdotdir" || home.read(".zshrc") != original {
		t.Fatalf("%+v", reply)
	}
	if _, err := os.Stat(home.path(".config/agents-manager/shell-alias-backups")); err == nil {
		t.Fatal("no backup directory is created")
	}
}

func TestSyntaxFailureKeepsConfirmedBackupAndHidesShellStderr(t *testing.T) {
	home := newHome(t)
	shell := home.fakeZsh(true)
	original := "alias cc0='claude'\n"
	home.write("zshrc", original)
	prepared := home.worker(shell, "", "prepare", staged("zshrc", original, "# candidate\n"))
	if !prepared.ok() {
		t.Fatalf("%+v", prepared)
	}
	backup := *prepared.BackupPath
	reply := home.worker(shell, "", "commit", committing("zshrc", original, "# candidate\n", backup))
	if reply.ok() || reply.reason("") != "syntax_check_failed" || reply.BackupPath == nil || *reply.BackupPath != backup {
		t.Fatalf("%+v", reply)
	}
	raw, _ := json.Marshal(reply)
	if home.read(".zshrc") != original || mode(t, backup) != 0o600 || strings.Contains(string(raw), "PRIVATE_SYNTAX_ERROR") {
		t.Fatalf("%s", raw)
	}
}

func TestLocalBashFileWorkerPreservesCommonRcLinesAndRemovesOnlyTargetBytes(t *testing.T) {
	home := newHome(t)
	body := "CLAUDE_CONFIG_DIR=$HOME/.claude-cc0 claude --dangerously-skip-permissions"
	rc := "# keep bytes\nexport PATH=\"$PATH:$HOME/tools\" # keep PATH comment\nexport PS1='\\u@\\h:\\w\\$ '\nalias ll='ls -alF' # keep alias comment\nalias gst=\"git status\" # keep double quote alias\nalias cc0='" + body + "'\n"
	home.write("bash_profile", "# temp bash profile\nexport PATH=\"$PATH:$HOME/bin\"\nif [ -f \"$HOME/.bashrc\" ]; then\n  . \"$HOME/.bashrc\"\nfi\n")
	home.write("bashrc", rc)
	active := "alias cc0='" + body + "'\n"
	if got, found, err := parseProbe(active, "cc0", "local"); err != nil || !found || got != body {
		t.Fatalf("%q %v", got, err)
	}
	s, lcErr := home.worker("/bin/bash", "", "snapshot", nil).snapshot("local", "cc0")
	if lcErr != nil {
		t.Fatal(lcErr)
	}
	cand, lcErr := sourceCandidate(s, "cc0", active, "local")
	if lcErr != nil {
		t.Fatal(lcErr)
	}
	prepared := home.worker("/bin/bash", "", "prepare", staged(cand.Profile, cand.Original, cand.Replacement))
	if !prepared.ok() {
		t.Fatalf("%+v", prepared)
	}
	backup := *prepared.BackupPath
	if committed := home.worker("/bin/bash", "", "commit", committing(cand.Profile, cand.Original, cand.Replacement, backup)); !committed.ok() {
		t.Fatal(committed.reason(""))
	}
	if b, _ := os.ReadFile(backup); home.read(".bashrc") != strings.Replace(rc, active, "", 1) || string(b) != rc {
		t.Fatal("only the target bytes are removed")
	}
}

type testHosts struct {
	*portstest.FakeHostAuthority
	stale atomic.Bool
}

func (h *testHosts) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	if h.stale.Load() {
		return false, nil
	}
	if ok, err := h.IsCurrent(ctx, fence); err != nil || !ok {
		return false, err
	}
	return true, fn(ctx)
}

type keyFence struct {
	mu    sync.Mutex
	locks map[string]chan struct{}
}

func (f *keyFence) Exclusive(ctx context.Context, host, kind, identity string) (func(), error) {
	key := host + "\x00" + kind + "\x00" + identity
	f.mu.Lock()
	ch, ok := f.locks[key]
	if !ok {
		ch = make(chan struct{}, 1)
		f.locks[key] = ch
	}
	f.mu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type remote struct {
	t       *testing.T
	ctx     context.Context
	store   *db.CoreStore
	hosts   *testHosts
	cache   *tools.Cache
	home    *tempHome
	host    string
	project string
	shell   string
	svc     *Service
	config  []tools.Identity

	workerCalls atomic.Int32
	changed     atomic.Int32
	original    string

	pauseWhenAliasPresent *bool
	paused                atomic.Bool
	reached               chan struct{}
	release               chan struct{}
	onPause               func()

	loseCommit, losePrepare, failCommitThenEdit bool
	probeErr                                    error
	garbleAfter                                 string
}

const remoteBody = "CLAUDE_CONFIG_DIR=$HOME/.claude-cc0 claude --dangerously-skip-permissions"

func (r *remote) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	if fence.HostID != r.host {
		return ports.ExecResult{}, errors.New("wrong host")
	}
	if cmd == probeCommand(r.home.dir, r.shell, "cc0") {
		if r.probeErr != nil {
			return ports.ExecResult{}, r.probeErr
		}
		content, _ := os.ReadFile(r.home.path(".zshrc"))
		alias := ""
		for _, line := range strings.Split(string(content), "\n") {
			if strings.HasPrefix(strings.TrimLeft(line, " \t"), "alias cc0=") {
				alias = line + "\n"
				break
			}
		}
		if r.pauseWhenAliasPresent != nil && *r.pauseWhenAliasPresent == (alias != "") && !r.paused.Swap(true) {
			close(r.reached)
			<-r.release
			if r.onPause != nil {
				r.onPause()
			}
		}
		if alias == "" && r.garbleAfter != "" {
			alias = r.garbleAfter
		}
		return ports.ExecResult{Stdout: alias + probeSentinel + "\n"}, nil
	}
	if cmd != workerCommand(false, "", "") || stdin == nil {
		return ports.ExecResult{}, fmt.Errorf("unexpected fake SSH command: %.60s", cmd)
	}
	if budget, ok := ports.ExecBudget(ctx); !ok || budget != hostIOTimeout {
		return ports.ExecResult{}, errors.New("the worker runs under the 20 s budget")
	}
	r.workerCalls.Add(1)
	var req struct {
		Action string `json:"action"`
	}
	_ = json.Unmarshal(stdin, &req)
	out, err := pythonWorker(r.home.dir, r.shell, nil, stdin)
	if err != nil {
		return ports.ExecResult{ExitCode: 1}, nil
	}
	switch {
	case r.failCommitThenEdit && req.Action == "commit":
		if err := os.WriteFile(r.home.path(".zshrc"), []byte("# external edit must survive\n"), 0o600); err != nil {
			return ports.ExecResult{}, err
		}
		return ports.ExecResult{Stdout: `{"ok":false,"reason":"commit_failed","replaced":true}`}, nil
	case r.losePrepare && req.Action == "prepare":
		return ports.ExecResult{}, errors.New("fake transport lost prepare response")
	case r.loseCommit && req.Action == "commit":
		return ports.ExecResult{}, errors.New("fake transport lost commit response")
	}
	return ports.ExecResult{Stdout: string(out)}, nil
}

func (r *remote) exec(stmt string, args ...any) {
	r.t.Helper()
	if err := r.store.Write(r.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(r.ctx, stmt, args...)
		return err
	}); err != nil {
		r.t.Fatalf("%s: %v", stmt, err)
	}
}

func (r *remote) addClaudeRef(id string) {
	r.exec("INSERT INTO bots (id,project_id,name,kind,identity,hook_token,created_at) VALUES (?,?,?,'claude','cc0',?,?)", id, r.project, id, "tok-"+id, db.Now())
}

func newRemote(t *testing.T, edit func(r *remote)) *remote {
	t.Helper()
	t.Parallel()
	home := newHome(t)
	store, _ := testdb.ShadowStore(t, "")
	r := &remote{
		t: t, ctx: context.Background(), store: store, home: home, host: "m4p-fake", project: "p-remote",
		hosts: &testHosts{FakeHostAuthority: portstest.NewFakeHostAuthority(nil)}, cache: tools.NewCache(),
		reached: make(chan struct{}), release: make(chan struct{}),
	}
	r.shell = home.fakeZsh(false)
	home.write("zshenv", "# fake zsh startup\n")
	r.original = "# keep remote\nalias cc0='" + remoteBody + "'\nalias ll='ls -alF'\n"
	home.write("zshrc", r.original)
	r.exec("INSERT INTO projects (id,path,label,host,created_at) VALUES (?, '/tmp/fake-remote', 'fake-remote', ?, ?)", r.project, r.host, db.Now())
	r.hosts.SetLive(r.host, 1)
	r.hosts.SetHome(r.host, home.dir)
	fence, _ := r.hosts.Fence(r.ctx, r.host)
	if !r.cache.Publish(r.ctx, r.hosts, r.host, tools.HostTools{
		Identities:      map[string]tools.IdentityInfo{"cc0": {Name: "cc0", Kind: "claude", Source: tools.SourceShell}},
		ShellIdentities: []tools.Identity{{Name: "cc0", Kind: "claude"}, {Name: "cc1", Kind: "claude"}},
	}, *fence) {
		t.Fatal("seed the tools cache")
	}
	if edit != nil {
		edit(r)
	}
	svc, err := New(Deps{
		Store: store, Hosts: r.hosts, Exec: r,
		Identities:  CacheIdentities{Cache: r.cache, Auth: r.hosts, Configured: func(context.Context) []tools.Identity { return r.config }},
		Fence:       &keyFence{locks: map[string]chan struct{}{}},
		HostChanged: func(context.Context, ports.HostFence) { r.changed.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	r.svc = svc
	return r
}

func (r *remote) delete() (map[string]any, map[string]any, int) {
	r.t.Helper()
	out, err := r.svc.Delete(r.ctx, r.host, "cc0")
	if err == nil {
		return out, nil, 200
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		r.t.Fatalf("not an LcError: %v", err)
	}
	raw, _ := json.Marshal(lc.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	return nil, body, lc.HTTPStatus()
}

func (r *remote) zshrc() string { return r.home.read(".zshrc") }

func fileText(t *testing.T, path any) string {
	t.Helper()
	b, err := os.ReadFile(path.(string))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRemoteSuccessReturnsRetainedBackup(t *testing.T) {
	r := newRemote(t, nil)
	out, body, _ := r.delete()
	if out == nil {
		t.Fatalf("%v", body)
	}
	backup := out["backup_path"].(string)
	if fileText(t, backup) != r.original || mode(t, backup) != 0o600 {
		t.Fatal("the backup holds the original, privately")
	}
	if strings.Contains(r.zshrc(), "alias cc0=") || !strings.Contains(r.zshrc(), "alias ll='ls -alF'") {
		t.Fatalf("%q", r.zshrc())
	}
	if out["ok"] != true || out["host"] != r.host || out["kind"] != "claude" || out["identity"] != "cc0" || out["warning"] != "external_editor_window" || len(out) != 6 {
		t.Fatalf("%v", out)
	}
	shell, known := r.cache.ShellIdentities(r.host)
	if !known || len(shell) != 1 || shell[0].Name != "cc1" || r.changed.Load() != 1 || r.workerCalls.Load() != 3 {
		t.Fatalf("the cache drops the alias and the host change is announced: %v", shell)
	}
	if !strings.HasPrefix(backup, r.home.dir+"/.config/agents-manager/shell-alias-backups/zshrc-") || len(filepath.Base(backup)) != len("zshrc-")+32+len(".bak") {
		t.Fatalf("backup name %s", backup)
	}
	_, body, status := r.delete()
	if status != 409 || body["reason"] != "alias_source_unknown" || r.workerCalls.Load() != 3 {
		t.Fatalf("a second delete finds nothing in the cache: %v", body)
	}
}

func TestLostPrepareReplyReconcilesTheKnownBackupBeforeCommit(t *testing.T) {
	r := newRemote(t, func(r *remote) { r.losePrepare = true })
	out, body, _ := r.delete()
	if out == nil {
		t.Fatalf("%v", body)
	}
	if fileText(t, out["backup_path"]) != r.original || r.workerCalls.Load() != 4 || strings.Contains(r.zshrc(), "alias cc0=") {
		t.Fatalf("calls %d", r.workerCalls.Load())
	}
}

func TestFailedCommitAndFailedRestoreReportRestoreConflictAndKeepExternalEdit(t *testing.T) {
	r := newRemote(t, func(r *remote) { r.failCommitThenEdit = true })
	_, body, status := r.delete()
	if status != 409 || body["reason"] != "alias_restore_conflict" || body["restored"] != false {
		t.Fatalf("%v", body)
	}
	if st, err := os.Stat(body["backup_path"].(string)); err != nil || !st.Mode().IsRegular() || r.zshrc() != "# external edit must survive\n" {
		t.Fatal("the backup stays and the external edit survives")
	}
	if r.changed.Load() != 0 {
		t.Fatal("nothing is announced")
	}
}

func TestAPreexistingExactHostReferenceBlocksBeforeAnyRemoteFileIO(t *testing.T) {
	r := newRemote(t, nil)
	r.addClaudeRef("uses-cc0")
	_, body, status := r.delete()
	refs, _ := body["refs"].([]any)
	if status != 409 || body["reason"] != "identity_in_use" || len(refs) != 1 {
		t.Fatalf("%v", body)
	}
	if ref := refs[0].(map[string]any); ref["type"] != "bot" || ref["id"] != "uses-cc0" || len(ref) != 2 {
		t.Fatalf("%v", ref)
	}
	if r.workerCalls.Load() != 0 || r.zshrc() != r.original {
		t.Fatal("pre-reference check must precede worker writes and snapshots")
	}
	if _, has := body["backup_path"]; has || body["host"] != r.host || body["kind"] != "claude" || body["identity"] != "cc0" || body["error"] != "conflict" {
		t.Fatalf("%v", body)
	}
}

func TestALostCommitReplyAttemptsConditionalRestoreAndReturnsTheConfirmedBackup(t *testing.T) {
	r := newRemote(t, func(r *remote) { r.loseCommit = true })
	_, body, status := r.delete()
	if status != 409 || body["reason"] != "alias_commit_outcome_unknown" || body["restored"] != true {
		t.Fatalf("%v", body)
	}
	if fileText(t, body["backup_path"]) != r.original || r.zshrc() != r.original {
		t.Fatal("the original is back")
	}
}

func (r *remote) pauseWhen(aliasPresent bool) { r.pauseWhenAliasPresent = &aliasPresent }

func (r *remote) waitPaused() {
	r.t.Helper()
	select {
	case <-r.reached:
	case <-time.After(10 * time.Second):
		r.t.Fatal("the probe was never reached")
	}
}

func TestAReferenceAddedAfterRemoteCommitCausesConditionalRestoreWithReference(t *testing.T) {
	r := newRemote(t, func(r *remote) { r.pauseWhen(false) })
	type result struct {
		body   map[string]any
		status int
	}
	done := make(chan result, 1)
	go func() {
		_, body, status := r.delete()
		done <- result{body, status}
	}()
	r.waitPaused()
	r.addClaudeRef("appeared-after-commit")
	close(r.release)
	got := <-done
	refs, _ := got.body["refs"].([]any)
	if got.status != 409 || got.body["reason"] != "alias_new_reference" || got.body["restored"] != true || len(refs) != 1 || refs[0].(map[string]any)["id"] != "appeared-after-commit" {
		t.Fatalf("%v", got.body)
	}
	if r.zshrc() != r.original || fileText(t, got.body["backup_path"]) != r.original {
		t.Fatal("the original is back")
	}
	if shell, _ := r.cache.ShellIdentities(r.host); len(shell) != 2 || r.changed.Load() != 0 {
		t.Fatal("the cache keeps the alias")
	}
}

func TestASecondSameHostDeleteWaitsForTheFirstToFinish(t *testing.T) {
	r := newRemote(t, func(r *remote) { r.pauseWhen(true) })
	first := make(chan map[string]any, 1)
	go func() {
		out, _, _ := r.delete()
		first <- out
	}()
	r.waitPaused()
	if r.workerCalls.Load() != 1 {
		t.Fatal("first handler has taken its snapshot and is paused during pre-probe")
	}
	second := make(chan map[string]any, 1)
	go func() {
		_, body, _ := r.delete()
		second <- body
	}()
	select {
	case <-second:
		t.Fatal("the same identity must remain behind the first request's fence")
	case <-time.After(100 * time.Millisecond):
	}
	if r.workerCalls.Load() != 1 {
		t.Fatal("the waiting request performed no helper IO")
	}
	close(r.release)
	if out := <-first; out == nil || out["ok"] != true {
		t.Fatalf("%v", out)
	}
	if body := <-second; body["reason"] != "alias_source_unknown" {
		t.Fatalf("after acquiring the lock, the second request sees the first deletion in cache: %v", body)
	}
	if r.workerCalls.Load() != 3 {
		t.Fatal("only first snapshot, prepare, and commit reached the fake host worker")
	}
}

func TestDeleteRefusesWhatItCannotAttributeToTheShell(t *testing.T) {
	r := newRemote(t, func(r *remote) { r.config = []tools.Identity{{Name: "cc0", Kind: "claude", Host: r.host}} })
	if _, body, status := r.delete(); status != 409 || body["reason"] != "identity_source_mismatch" || r.workerCalls.Load() != 0 {
		t.Fatalf("a config identity takes precedence: %v", body)
	}
	r.config = nil
	_, err := r.svc.Delete(r.ctx, "nowhere", "cc0")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcNotFoundValue || lc.Body["reason"] != "host_not_found" || lc.Body["error"] != "not_found" || lc.Body["host"] != "nowhere" {
		t.Fatalf("%v", err)
	}
	r.hosts.stale.Store(true)
	if _, body, status := r.delete(); status != 409 || body["reason"] != "host_superseded" || r.workerCalls.Load() != 0 {
		t.Fatalf("%v", body)
	}
	r.hosts.stale.Store(false)
	canceled, cancel := context.WithCancel(r.ctx)
	cancel()
	if _, err := r.svc.Delete(canceled, r.host, "cc0"); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if r.zshrc() != r.original {
		t.Fatal("nothing was written")
	}
}

func TestAHostThatChangedHandsBeforeTheCacheRefreshKeepsTheBackupInTheAnswer(t *testing.T) {
	r := newRemote(t, func(r *remote) {
		r.pauseWhen(false)
		r.onPause = func() { r.hosts.SetLive(r.host, 2) }
	})
	close(r.release)
	_, body, status := r.delete()
	if status != 409 || body["reason"] != "host_superseded" || fileText(t, body["backup_path"]) != r.original {
		t.Fatalf("%v", body)
	}
	if shell, _ := r.cache.ShellIdentities(r.host); len(shell) != 2 || r.changed.Load() != 0 || strings.Contains(r.zshrc(), "alias cc0=") {
		t.Fatal("the alias is gone on the host but the cache of the new authority is left alone")
	}
}

func TestAPostWriteProbeThatFailsOrStillSeesTheAliasRestoresTheOriginal(t *testing.T) {
	for name, c := range map[string]struct {
		garble string
		fail   bool
		reason string
	}{
		"still defined": {"alias cc0='claude'\n", false, "alias_still_defined"},
		"unreadable":    {"alias cc0='rm -rf /'\n", false, "alias_probe_failed"},
		"probe error":   {"", true, "alias_probe_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRemote(t, func(r *remote) {
				r.garbleAfter = c.garble
				if c.fail {
					r.pauseWhen(false)
					close(r.release)
				}
			})
			if c.fail {
				r.pauseWhenAliasPresent = nil
				calls := 0
				r.svc.deps.Exec = execFunc(func(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
					if stdin == nil {
						calls++
						if calls == 2 {
							return ports.ExecResult{ExitCode: 1}, nil
						}
					}
					return r.Exec(ctx, fence, cmd, stdin)
				})
			}
			_, body, status := r.delete()
			if status != 409 || body["reason"] != c.reason || body["restored"] != true || r.zshrc() != r.original {
				t.Fatalf("%v", body)
			}
		})
	}
	r := newRemote(t, func(r *remote) { r.probeErr = errors.New("ssh down") })
	if _, body, _ := r.delete(); body["reason"] != "alias_probe_failed" || body["message"] != "The host login shell could not be queried safely." || r.workerCalls.Load() != 1 {
		t.Fatalf("%v", body)
	}
}

type execFunc func(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error)

func (f execFunc) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	return f(ctx, fence, cmd, stdin)
}

func TestTheLocalHostRunsTheWorkerAndTheProbeThroughOneQuotedShellCommand(t *testing.T) {
	bash := "/bin/bash"
	if _, err := os.Stat(bash); err != nil {
		t.Skip("bash is not installed here")
	}
	t.Parallel()
	base := newHome(t)
	home := &tempHome{t: t, dir: base.path("ho me's $(touch pwned) dir")}
	if err := os.Mkdir(home.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	original := "# rc\nalias cc0='claude'\nalias ll='ls -alF'\n"
	home.write("bash_profile", ". \"$HOME/.bashrc\"\n")
	home.write("bashrc", original)
	store, _ := testdb.ShadowStore(t, "")
	hosts := &testHosts{FakeHostAuthority: portstest.NewFakeHostAuthority(nil)}
	hosts.SetLive("local", 1)
	hosts.SetHome("local", home.dir)
	cache := tools.NewCache()
	fence, _ := hosts.Fence(context.Background(), "local")
	cache.Publish(context.Background(), hosts, "local", tools.HostTools{ShellIdentities: []tools.Identity{{Name: "cc0", Kind: "claude"}}}, *fence)
	scratch := t.TempDir()
	svc, err := New(Deps{
		Store: store, Hosts: hosts,
		Exec: execFunc(func(ctx context.Context, _ ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
			c := exec.CommandContext(ctx, "/bin/sh", "-c", cmd)
			c.Env, c.Dir = cleanEnv("HOME=/nonexistent", "SHELL=/bin/false"), scratch
			if stdin != nil {
				c.Stdin = bytes.NewReader(stdin)
			}
			out, err := c.Output()
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return ports.ExecResult{Stdout: string(out), ExitCode: exit.ExitCode()}, nil
			}
			return ports.ExecResult{Stdout: string(out)}, err
		}),
		Identities:  CacheIdentities{Cache: cache, Auth: hosts, Configured: func(context.Context) []tools.Identity { return nil }},
		Fence:       &keyFence{locks: map[string]chan struct{}{}},
		HostChanged: func(context.Context, ports.HostFence) {},
		LocalShell:  func() string { return bash },
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := svc.Delete(context.Background(), "local", "cc0")
	if err != nil {
		t.Fatal(err)
	}
	if home.read(".bashrc") != "# rc\nalias ll='ls -alF'\n" || fileText(t, out["backup_path"]) != original {
		t.Fatalf("%q", home.read(".bashrc"))
	}
	for _, dir := range []string{scratch, home.dir, base.dir} {
		if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
			t.Fatal("the home path was executed as a command")
		}
	}
}

func TestNewRefusesMissingDependencies(t *testing.T) {
	if _, err := New(Deps{}); !errors.Is(err, ErrNotReady) {
		t.Fatalf("%v", err)
	}
	a, _ := randomToken()
	b, _ := randomToken()
	if len(a) != 32 || a == b {
		t.Fatal("tokens are random")
	}
}
