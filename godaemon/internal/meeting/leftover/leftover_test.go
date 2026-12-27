//go:build unix

package leftover

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type host struct {
	home           string
	up, configured bool
	stuck          bool
	calls          []string
}

func (h *host) Known(string) (bool, bool) { return h.up, h.configured }
func (h *host) CloseGuestPane(_ context.Context, _, workspace string) error {
	h.calls = append(h.calls, "close "+workspace)
	if h.stuck {
		return errors.New("stuck")
	}
	return nil
}
func (h *host) SweepGuestPanes(context.Context, string) error {
	h.calls = append(h.calls, "sweep")
	return nil
}
func (h *host) Exec(ctx context.Context, _, script string, _ []byte) (int, string, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	cmd.Env = []string{"HOME=" + h.home, "PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), string(out), nil
	}
	return 0, string(out), err
}

func TestAGuestOfThePreviousVersionIsRemovedOnce(t *testing.T) {
	const session = "0a1b2c3d-0000-4000-8000-00000000abcd"
	put := func(path string) string {
		t.Helper()
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte("x"), 0o600)); err != nil {
			t.Fatal(err)
		}
		return path
	}
	there := func(path string) bool { _, err := os.Lstat(path); return err == nil }
	h := &host{home: t.TempDir(), configured: true, stuck: true}
	g := Guest{Dir: t.TempDir(), Host: h}
	base := filepath.Join(h.home, "x", folderName)
	dir := filepath.Join(base, "g.AAAAAAAA")
	left := []string{put(filepath.Join(dir, "input")), put(filepath.Join(base, "empty", briefingFile)), put(filepath.Join(h.home, ".claude", "projects", "-p", session+".jsonl"))}
	other := put(filepath.Join(h.home, ".claude", "projects", "-p", "other.jsonl"))
	raw, _ := json.Marshal(record{Host: "mac", Dir: dir, Workspace: "w1", Session: session})
	if err := os.WriteFile(g.path(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	g.Remove(t.Context())
	if len(h.calls) != 0 || !there(g.path()) {
		t.Fatal("an offline host was given up", h.calls)
	}
	h.up = true
	g.Remove(t.Context())
	if !there(left[0]) || !there(g.path()) {
		t.Fatal("given up while the pane is open")
	}
	h.stuck, h.calls = false, nil
	g.Remove(t.Context())
	for _, p := range append(left, g.path()) {
		if there(p) {
			t.Error("still there:", p)
		}
	}
	if !there(other) || strings.Join(h.calls, ",") != "close w1,sweep" {
		t.Error(h.calls)
	}
	g.Remove(t.Context())
	if len(h.calls) != 2 {
		t.Error("asked again", h.calls)
	}
}

func TestAStrangeRecordRemovesNothingElse(t *testing.T) {
	for _, r := range []record{{Host: "mac", Dir: "/"}, {Host: "mac", Dir: "/home/x"}, {Host: "mac", Dir: "/x/meeting-guest/../g.AAAAAAAA", Session: "*"}, {Host: "mac", Dir: "meeting-guest/g.AAAAAAAA", Session: "a b"}} {
		if s := r.script(); strings.Contains(s, "rm ") {
			t.Error(s)
		}
	}
	g := Guest{Dir: t.TempDir(), Host: &host{}}
	for _, raw := range []string{"", "{}", `{"host":"gone"}`} {
		if err := os.WriteFile(g.path(), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		g.Remove(t.Context())
		if _, err := os.Stat(g.path()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%q is kept", raw)
		}
	}
}
