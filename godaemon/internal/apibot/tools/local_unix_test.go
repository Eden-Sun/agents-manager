//go:build unix

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"golang.org/x/sys/unix"
)

type fakeSandbox struct {
	specs []ports.SandboxSpec
	res   ports.ExecResult
	err   error
}

func (*fakeSandbox) PortMode() ports.Mode { return ports.ModeReplay }

func (f *fakeSandbox) ExecSandboxed(_ context.Context, spec ports.SandboxSpec) (ports.ExecResult, error) {
	f.specs = append(f.specs, spec)
	return f.res, f.err
}

func localLimits() Limits { return Limits{Timeout: time.Second, OutputBytes: 1024} }

func newLocalFor(t *testing.T, dir string, sb ports.SandboxExecPort) *Local {
	t.Helper()
	l, err := NewLocal(LocalConfig{Root: dir, Limits: localLimits(), Sandbox: sb})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func edit(t *testing.T, l *Local, in map[string]any) (string, error) {
	t.Helper()
	return l.Execute(context.Background(), Call{Name: editorTool, Input: in})
}

func mustEdit(t *testing.T, l *Local, in map[string]any) string {
	t.Helper()
	out, err := edit(t, l, in)
	if err != nil {
		t.Fatalf("%v: %v", in, err)
	}
	return out
}

func TestLocalEditorCreateViewReplaceInsertAndRefuseAmbiguousEdits(t *testing.T) {
	dir := t.TempDir()
	l := newLocalFor(t, dir, &fakeSandbox{})
	mustEdit(t, l, map[string]any{"command": "create", "path": "test", "file_text": "one\ntwo\n"})
	if got := mustEdit(t, l, map[string]any{"command": "view", "path": "test", "view_range": []any{json.Number("2"), json.Number("-1")}}); got != "2\ttwo\n" {
		t.Fatalf("%q", got)
	}
	if got := mustEdit(t, l, map[string]any{"command": "view", "path": "/workspace"}); got != "test" {
		t.Fatalf("%q", got)
	}
	if got := mustEdit(t, l, map[string]any{"command": "view", "path": "."}); got != "test" {
		t.Fatalf("%q", got)
	}
	mustEdit(t, l, map[string]any{"command": "str_replace", "path": "test", "old_str": "two", "new_str": "three"})
	mustEdit(t, l, map[string]any{"command": "insert", "path": "/workspace/test", "insert_line": float64(1), "new_str": "middle"})
	raw, err := os.ReadFile(filepath.Join(dir, "test"))
	if err != nil || string(raw) != "one\nmiddle\nthree\n" {
		t.Fatalf("%q %v", raw, err)
	}
	if _, err := edit(t, l, map[string]any{"command": "str_replace", "path": "test", "old_str": "e", "new_str": "x"}); err == nil {
		t.Fatal("an ambiguous replacement must be refused")
	}
	if _, err := edit(t, l, map[string]any{"command": "create", "path": "test", "file_text": "overwrite"}); err == nil {
		t.Fatal("create must never overwrite")
	}
	if got := mustEdit(t, l, map[string]any{"command": "view", "path": filepath.Join(l.Root(), "test")}); !strings.HasPrefix(got, "1\tone\n") {
		t.Fatalf("an absolute path under the worktree must resolve, got %q", got)
	}
}

func TestLocalEditorDeniesTraversalSymlinksHardlinksAndOversizeWithoutWrites(t *testing.T) {
	base := t.TempDir()
	tree, outside := filepath.Join(base, "tree"), filepath.Join(base, "outside")
	for _, d := range []string{tree, outside} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(tree, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(secret, filepath.Join(tree, "hard")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("inner", filepath.Join(tree, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "inner"), []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := newLocalFor(t, tree, &fakeSandbox{})
	want := map[string]string{
		"../secret":     "invalid path traversal",
		secret:          "path outside worktree",
		"escape/secret": "symlink escape denied",
		"hard":          "only single-link regular files are editable",
		"link":          "path open refused",
	}
	for path, reason := range want {
		_, err := edit(t, l, map[string]any{"command": "str_replace", "path": path, "old_str": "untouched", "new_str": "bad"})
		if err == nil || err.Error() != reason {
			t.Errorf("%s: got %v, want %s", path, err, reason)
		}
	}
	if _, err := edit(t, l, map[string]any{"command": "create", "path": "escape/new", "file_text": "bad"}); err == nil || err.Error() != "symlink escape denied" {
		t.Fatalf("create through a symlinked directory: %v", err)
	}
	if _, err := edit(t, l, map[string]any{"command": "create", "path": "new", "file_text": strings.Repeat("x", maxFile+1)}); err == nil || err.Error() != "file size limit exceeded" {
		t.Fatalf("oversize create: %v", err)
	}
	for _, p := range []string{filepath.Join(tree, "new"), filepath.Join(outside, "new")} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("%s must not exist", p)
		}
	}
	for _, p := range []string{secret, filepath.Join(tree, "inner")} {
		if raw, _ := os.ReadFile(p); string(raw) != "untouched" {
			t.Fatalf("%s was written: %q", p, raw)
		}
	}
}

func TestLocalEditorRefusalsMatchTheRustMessages(t *testing.T) {
	dir := t.TempDir()
	l := newLocalFor(t, dir, &fakeSandbox{})
	if err := os.WriteFile(filepath.Join(dir, "bin"), []byte{0xff, 0xfe}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		in   map[string]any
		want string
	}{
		{map[string]any{"path": "x"}, "missing editor command"},
		{map[string]any{"command": "view"}, "missing path"},
		{map[string]any{"command": "delete", "path": "x"}, "unsupported editor command"},
		{map[string]any{"command": "create", "path": "x"}, "missing file_text"},
		{map[string]any{"command": "create", "path": "", "file_text": "x"}, "file path required"},
		{map[string]any{"command": "view", "path": "missing"}, "path cannot be resolved"},
		{map[string]any{"command": "view", "path": "sub", "view_range": []any{json.Number("1"), json.Number("1")}}, "view_range requires a file"},
		{map[string]any{"command": "str_replace", "path": "sub", "old_str": "a", "new_str": "b"}, "path open refused"},
		{map[string]any{"command": "view", "path": "bin"}, "file read failed or not UTF-8"},
		{map[string]any{"command": "insert", "path": "bin", "new_str": "x"}, "file read failed or not UTF-8"},
		{map[string]any{"command": "create", "path": "sub/../y", "file_text": "x"}, "invalid path traversal"},
	}
	for _, c := range cases {
		if _, err := edit(t, l, c.in); err == nil || err.Error() != c.want {
			t.Errorf("%v: got %v, want %s", c.in, err, c.want)
		}
	}
	if _, err := l.Execute(context.Background(), Call{Name: "other"}); err == nil || err.Error() != "unsupported tool" {
		t.Fatal(err)
	}
	if _, err := NewLocal(LocalConfig{Root: filepath.Join(dir, "missing"), Limits: localLimits(), Sandbox: &fakeSandbox{}}); err == nil || err.Error() != "invalid worktree" {
		t.Fatal(err)
	}
	if _, err := NewLocal(LocalConfig{Root: filepath.Join(dir, "bin"), Limits: localLimits(), Sandbox: &fakeSandbox{}}); err == nil || err.Error() != "worktree is not a directory" {
		t.Fatal(err)
	}
	if _, err := NewLocal(LocalConfig{Root: dir, Limits: Limits{}, Sandbox: &fakeSandbox{}}); err == nil || err.Error() != "invalid command limits" {
		t.Fatal(err)
	}
}

func TestLocalEditorFDPinsIdentityAcrossWorkspaceReplacement(t *testing.T) {
	base := t.TempDir()
	workspace, original := filepath.Join(base, "workspace"), filepath.Join(base, "original")
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	l := newLocalFor(t, workspace, &fakeSandbox{})
	var before, after, replacement unix.Stat_t
	if err := unix.Fstat(int(l.Workspace().Fd()), &before); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(workspace, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Fstat(int(l.Workspace().Fd()), &after); err != nil {
		t.Fatal(err)
	}
	if err := unix.Stat(workspace, &replacement); err != nil {
		t.Fatal(err)
	}
	if before.Dev != after.Dev || before.Ino != after.Ino {
		t.Fatal("the pinned descriptor must keep its identity")
	}
	if after.Dev == replacement.Dev && after.Ino == replacement.Ino {
		t.Fatal("the replacement directory must be a different inode")
	}
	if _, err := edit(t, l, map[string]any{"command": "create", "path": "marker", "file_text": "x"}); err == nil {
		if _, statErr := os.Lstat(filepath.Join(workspace, "marker")); statErr == nil {
			t.Fatal("the replacement directory must never receive the write")
		}
	}
}

func TestLocalBashKillGuardRunsBeforeIsolationOrSpawn(t *testing.T) {
	sb := &fakeSandbox{}
	l := newLocalFor(t, t.TempDir(), sb)
	_, err := l.Execute(context.Background(), Call{Name: "bash", Input: map[string]any{"command": "pkill -f node"}})
	if err == nil || err.Error() != killguard.CheckCommand("pkill -f node").Reason || len(sb.specs) != 0 {
		t.Fatalf("%v, sandbox calls %d", err, len(sb.specs))
	}
}

func TestLocalBashPassesThePinnedWorkspaceAndMapsResults(t *testing.T) {
	sb := &fakeSandbox{res: ports.ExecResult{Stdout: "out", Stderr: "err"}}
	l := newLocalFor(t, t.TempDir(), sb)
	run := func(in map[string]any) (string, error) {
		return l.Execute(context.Background(), Call{Name: "bash", Input: in})
	}
	if got, err := run(map[string]any{"command": "true"}); err != nil || got != "outerr" {
		t.Fatalf("%q %v", got, err)
	}
	spec := sb.specs[0]
	if spec.Root != l.Root() || spec.Workspace != l.Workspace() || spec.Command != "true" || spec.Timeout != time.Second || spec.OutputBytes != 1024 {
		t.Fatalf("sandbox spec = %+v", spec)
	}
	sb.res.ExitCode = 3
	if _, err := run(map[string]any{"command": "false"}); err == nil || err.Error() != "command failed: outerr" {
		t.Fatal(err)
	}
	for _, msg := range []string{"bash isolation unavailable", "command output limit exceeded", "command timed out", "isolated command could not start"} {
		sb.err = ports.NewPortError(ports.PortUnavailable, msg)
		if _, err := run(map[string]any{"command": "true"}); err == nil || err.Error() != msg {
			t.Fatalf("got %v, want %s", err, msg)
		}
	}
	sb.err = nil
	calls := len(sb.specs)
	refused := map[string]map[string]any{
		"persistent shell restart is unsupported": {"restart": true},
		"missing command":                         {},
		"command is too large":                    {"command": strings.Repeat("x", maxCommand+1)},
	}
	for want, in := range refused {
		if _, err := run(in); err == nil || err.Error() != want {
			t.Errorf("got %v, want %s", err, want)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.Execute(ctx, Call{Name: "bash", Input: map[string]any{"command": "true"}}); err == nil || err.Error() != "cancelled" {
		t.Fatal(err)
	}
	if len(sb.specs) != calls {
		t.Fatal("refused commands must never reach the sandbox")
	}
}

func TestLocalBashRejectsUnavailableIsolationAndNeverRunsHostShell(t *testing.T) {
	dir := t.TempDir()
	port := hostexec.New(hostexec.Config{Local: localfs.New()})
	l := newLocalFor(t, dir, port)
	_, err := l.Execute(context.Background(), Call{Name: "bash", Input: map[string]any{"command": "touch should-not-exist"}})
	_, statErr := os.Lstat(filepath.Join(dir, "should-not-exist"))
	if err == nil {
		if statErr != nil {
			t.Fatal("a successful sandboxed command must have written inside the worktree")
		}
		return
	}
	if statErr == nil {
		t.Fatalf("a refused command must not run on the host: %v", err)
	}
}

func TestLocalEditorStopsReadingADirectoryOnceItPassesTheOutputLimit(t *testing.T) {
	dir := t.TempDir()
	const files = 6 * listBatch
	for i := range files {
		name := fmt.Sprintf("%04d-%s", i, strings.Repeat("n", 95))
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	batches, read := 0, 0
	prev := readDirBatch
	readDirBatch = func(f *os.File, n int) ([]string, error) {
		names, err := prev(f, n)
		batches++
		read += len(names)
		return names, err
	}
	t.Cleanup(func() { readDirBatch = prev })
	l := newLocalFor(t, dir, &fakeSandbox{})
	if _, err := edit(t, l, map[string]any{"command": "view", "path": "."}); err == nil || err.Error() != "directory output limit exceeded" {
		t.Fatalf("an oversize directory = %v", err)
	}
	if batches != 1 || read >= files {
		t.Fatalf("read %d entries in %d batches; the listing must stop at the first batch past %d bytes", read, batches, maxOutput)
	}
}

func TestLocalEditorAtomicReplaceKeepsModeAndChangesInode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(target, []byte("one\ntwo\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	var before unix.Stat_t
	if err := unix.Stat(target, &before); err != nil {
		t.Fatal(err)
	}
	l := newLocalFor(t, dir, &fakeSandbox{})
	mustEdit(t, l, map[string]any{"command": "str_replace", "path": "f.txt", "old_str": "two", "new_str": "TWO"})
	var after unix.Stat_t
	if err := unix.Stat(target, &after); err != nil {
		t.Fatal(err)
	}
	if after.Dev == before.Dev && after.Ino == before.Ino {
		t.Fatal("replace must swap in a new inode")
	}
	if after.Mode&0o777 != 0o640 {
		t.Fatalf("mode = %o; want 640", after.Mode&0o777)
	}
	if raw, _ := os.ReadFile(target); string(raw) != "one\nTWO\n" {
		t.Fatalf("content = %q", raw)
	}
	if got := dirNames(t, dir); got != "f.txt" {
		t.Fatalf("edit left entries behind: %v", got)
	}
}

func TestLocalEditorViewIgnoresAppendDuringRead(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "log.txt")
	if err := os.WriteFile(target, []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	appendOnce := func() {
		f, err := os.OpenFile(target, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return
		}
		_, _ = f.WriteString("three\n")
		_ = f.Close()
	}
	prev := duringLocalRead
	duringLocalRead = appendOnce
	t.Cleanup(func() { duringLocalRead = prev })
	l := newLocalFor(t, dir, &fakeSandbox{})
	if got := mustEdit(t, l, map[string]any{"command": "view", "path": "log.txt"}); got != "1\tone\n2\ttwo\n" {
		t.Fatalf("view during append = %q", got)
	}
	if err := os.WriteFile(target, []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := edit(t, l, map[string]any{"command": "str_replace", "path": "log.txt", "old_str": "two", "new_str": "TWO"}); err == nil || err.Error() != "file changed during edit" {
		t.Fatalf("edit during append error = %v; want file changed during edit", err)
	}
	if raw, _ := os.ReadFile(target); string(raw) != "one\ntwo\nthree\n" {
		t.Fatalf("appended content = %q", raw)
	}
	if got := dirNames(t, dir); got != "log.txt" {
		t.Fatalf("edit left entries behind: %v", got)
	}
}

func TestLocalEditorWritableFileInReadOnlyDirStillUpdates(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(sub, "f.txt")
	if err := os.WriteFile(target, []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var before unix.Stat_t
	if err := unix.Stat(target, &before); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sub, 0o755) })
	l := newLocalFor(t, dir, &fakeSandbox{})
	mustEdit(t, l, map[string]any{"command": "str_replace", "path": "sub/f.txt", "old_str": "two", "new_str": "TWO"})
	if raw, _ := os.ReadFile(target); string(raw) != "one\nTWO\n" {
		t.Fatalf("content = %q", raw)
	}
	var after unix.Stat_t
	if err := unix.Stat(target, &after); err != nil {
		t.Fatal(err)
	}
	if after.Dev != before.Dev || after.Ino != before.Ino {
		t.Fatal("read-only dir edit must keep the same inode (in-place copy)")
	}
	if got := dirNames(t, sub); got != "f.txt" {
		t.Fatalf("edit left entries behind: %v", got)
	}
}

func TestLocalEditorRejectsChangeDuringEdit(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(target, []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prev := beforeAtomicReplace
	beforeAtomicReplace = func() {
		_ = os.WriteFile(target, []byte("changed externally\n"), 0o644)
	}
	t.Cleanup(func() { beforeAtomicReplace = prev })
	l := newLocalFor(t, dir, &fakeSandbox{})
	_, err := edit(t, l, map[string]any{"command": "str_replace", "path": "f.txt", "old_str": "two", "new_str": "TWO"})
	if err == nil || err.Error() != "file changed during edit" {
		t.Fatalf("error = %v; want file changed during edit", err)
	}
	if raw, _ := os.ReadFile(target); string(raw) != "changed externally\n" {
		t.Fatalf("external change overwritten: %q", raw)
	}
	if got := dirNames(t, dir); got != "f.txt" {
		t.Fatalf("rejected edit left entries behind: %v", got)
	}
}
