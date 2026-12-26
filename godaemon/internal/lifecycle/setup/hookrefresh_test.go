package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestRefreshRemoteHooksReplacesOnlyHooksOfTheSameLayout(t *testing.T) {
	h := newHarness(t, "")
	home := t.TempDir()
	h.hosts.homes["box"] = home
	h.exec.handler = shellRun("HOME=" + home)
	host, _ := h.hosts.Lookup(t.Context(), "box")

	if r, err := h.RefreshRemoteHooks(t.Context(), host); err != nil || r.Updated != 0 {
		t.Fatal(r, err)
	}
	if left, _ := os.ReadDir(home); len(left) != 0 {
		t.Fatal("a host without bots got files", left)
	}

	root := filepath.Join(home, h.remoteRoot())
	bot := func(id string) string { return filepath.Join(root, "bots", id, "hook.sh") }
	want := RemoteHookSH(h.remoteRoot())
	older := strings.Replace(want, "am_slot", "am_slot_old", 1)
	otherLayout := strings.Replace(want, "shift 3", "shift 2", 1)
	write(t, bot("old"), older, 0o700)
	write(t, bot("odd mode"), older, 0o750)
	write(t, bot("same"), want, 0o700)
	write(t, bot("layout"), otherLayout, 0o700)
	write(t, filepath.Join(root, "bots/none/claude-settings.json"), "{}", 0o600)
	write(t, filepath.Join(root, "bots/old/claude-settings.json"), "{}", 0o600)
	write(t, filepath.Join(home, "elsewhere"), older, 0o700)
	if err := os.MkdirAll(filepath.Join(root, "bots/link"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "elsewhere"), bot("link")); err != nil {
		t.Fatal(err)
	}
	same, _ := os.Stat(bot("same"))

	h.exec.calls = nil
	r, err := h.RefreshRemoteHooks(t.Context(), host)
	if err != nil || r.Updated != 2 || !slices.Equal(r.OtherLayout, []string{"layout"}) || len(r.Failed) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if len(h.exec.calls) != 1 {
		t.Fatalf("%d round trips", len(h.exec.calls))
	}
	text := func(p string) string { data, _ := os.ReadFile(p); return string(data) }
	if text(bot("old")) != want || text(bot("odd mode")) != want || text(bot("layout")) != otherLayout || text(filepath.Join(home, "elsewhere")) != older {
		t.Fatal("wrong hooks were replaced")
	}
	if modeOf(t, bot("old")) != 0o700 || modeOf(t, bot("odd mode")) != 0o750 {
		t.Fatal("the mode changed")
	}
	if after, _ := os.Stat(bot("same")); !os.SameFile(same, after) || !same.ModTime().Equal(after.ModTime()) {
		t.Fatal("an equal hook was rewritten")
	}
	var files []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			files = append(files, strings.TrimPrefix(p, root+"/bots/"))
		}
		return nil
	})
	if !slices.Equal(files, []string{"layout/hook.sh", "link/hook.sh", "none/claude-settings.json", "odd mode/hook.sh", "old/claude-settings.json", "old/hook.sh", "same/hook.sh"}) {
		t.Fatal(files)
	}
	if r, err := h.RefreshRemoteHooks(t.Context(), host); err != nil || r.Updated != 0 {
		t.Fatal("not settled", r, err)
	}
}

func TestRefreshRemoteHooksGivesWayToABotStart(t *testing.T) {
	h := newHarness(t, "")
	home := t.TempDir()
	h.hosts.homes["box"] = home
	host, _ := h.hosts.Lookup(t.Context(), "box")
	hook := filepath.Join(home, h.remoteRoot(), "bots/b/hook.sh")
	write(t, hook, strings.Replace(RemoteHookSH(h.remoteRoot()), "am_slot", "am_slot_old", 1), 0o700)
	write(t, filepath.Join(home, "bin/cp"), "#!/bin/sh\n/bin/cp \"$@\" || exit 1\nprintf 'started later\\n' > \"$HOME/new\"\nmv -f \"$HOME/new\" '"+hook+"'\n", 0o755)
	h.exec.handler = shellRun("HOME="+home, "PATH="+filepath.Join(home, "bin")+":/usr/bin:/bin")
	r, err := h.RefreshRemoteHooks(t.Context(), host)
	data, _ := os.ReadFile(hook)
	if err != nil || r.Updated != 0 || string(data) != "started later\n" {
		t.Fatalf("%+v %v %q", r, err, data)
	}
	if left, _ := filepath.Glob(hook + ".tmp*"); len(left) != 0 {
		t.Fatal(left)
	}
}

func TestRefreshRemoteHooksReportsWhatItCouldNotDo(t *testing.T) {
	h := newHarness(t, "")
	host, _ := h.hosts.Lookup(t.Context(), "box")
	h.exec.handler = replies(func(string) (string, error) { return "AM_HOOK_FAILED b1\nAM_HOOKS_DONE 3\n", nil })
	if r, err := h.RefreshRemoteHooks(t.Context(), host); err != nil || r.Updated != 3 || !slices.Equal(r.Failed, []string{"b1"}) {
		t.Fatal(r, err)
	}
	h.exec.handler = replies(func(string) (string, error) { return "partial\n", nil })
	if _, err := h.RefreshRemoteHooks(t.Context(), host); err == nil {
		t.Fatal("an unconfirmed run passed")
	}
	h.exec.handler = replies(func(string) (string, error) { return "", errors.New("gone") })
	if _, err := h.RefreshRemoteHooks(t.Context(), host); err == nil {
		t.Fatal("a failed run passed")
	}
	h.Exec = deadlineExec{h.Exec, t}
	_, _ = h.RefreshRemoteHooks(t.Context(), host)
}

type deadlineExec struct {
	ports.HostExecPort
	t *testing.T
}

func (e deadlineExec) Exec(ctx context.Context, f ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	if _, ok := ctx.Deadline(); !ok {
		e.t.Error("the round trip has no time limit")
	}
	return e.HostExecPort.Exec(ctx, f, cmd, stdin)
}
