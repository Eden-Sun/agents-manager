//go:build unix

package clihooks

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func toolDir(t *testing.T, tools ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, tool := range tools {
		real, err := exec.LookPath(tool)
		if err != nil {
			t.Skip("no " + tool)
		}
		if err := os.Symlink(real, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func runGuardedDispatcher(t *testing.T, script, path, stdin string, env ...string) (string, time.Duration) {
	t.Helper()
	sh := filepath.Join(t.TempDir(), "agy-hook.sh")
	writeExec(t, sh, script)
	cmd := exec.Command(sh, "PreToolUse")
	cmd.Env = append([]string{"PATH=" + path, "AM_BOT_ID=b1", "AM_HOOK_TOKEN=t"}, env...)
	cmd.Stdin = strings.NewReader(stdin)
	started := time.Now()
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out), time.Since(started)
}

func TestAHangingGuardIsDeniedBeforeAgysOwnFiveSecondLimitWithOrWithoutATimeoutBinary(t *testing.T) {
	guard := filepath.Join(t.TempDir(), "hanging-guard")
	writeExec(t, guard, "#!/bin/sh\nsleep 30\n")
	for name, tools := range map[string][]string{"timeout binary": {"sleep", "timeout"}, "no timeout binary": {"sleep", "mktemp", "cat", "rm"}} {
		t.Run(name, func(t *testing.T) {
			out, took := runGuardedDispatcher(t, agy.DispatchScript(guard, "/no/such/data-dir", ""), toolDir(t, tools...), "{}")
			if strings.TrimSpace(out) != agy.UnavailableDecision() {
				t.Fatalf("agy must see our deny, got %q", out)
			}
			if took >= 5*time.Second {
				t.Fatalf("the deny took %v; agy cuts the hook off at 5s and then runs the tool", took)
			}
		})
	}
}

func TestWithoutATimeoutBinaryTheGuardStillReadsThePayloadAndItsDecisionReachesAgy(t *testing.T) {
	dir := t.TempDir()
	guard, seen := filepath.Join(dir, "guard"), filepath.Join(dir, "seen")
	deny := `{"decision":"deny","reason":"no"}`
	writeExec(t, guard, "#!/bin/sh\ncat > \"$AM_TEST_SEEN\"\nprintf '%s\\n' '"+deny+"'\n")
	payload := `{"toolCall":{"name":"run_command"}}`
	out, took := runGuardedDispatcher(t, agy.DispatchScript(guard, "/no/such/data-dir", ""), toolDir(t, "cat", "sleep", "mktemp", "rm"), payload, "AM_TEST_SEEN="+seen)
	if strings.TrimSpace(out) != deny || took >= 2*time.Second {
		t.Fatalf("out=%q took=%v", out, took)
	}
	if b, err := os.ReadFile(seen); err != nil || string(b) != payload {
		t.Fatalf("payload=%q err=%v", b, err)
	}
	writeExec(t, guard, "#!/bin/sh\ncat >/dev/null\n")
	if out, took := runGuardedDispatcher(t, agy.DispatchScript(guard, "/no/such/data-dir", ""), toolDir(t, "cat", "sleep", "mktemp", "rm"), payload); out != "" || took >= 2*time.Second {
		t.Fatalf("an allow prints nothing and does not wait for the watchdog: out=%q took=%v", out, took)
	}
}

type blindFS struct {
	ports.LocalFS
	hide string
}

func (b blindFS) Stat(ctx context.Context, path string) (fs.FileInfo, error) {
	if path == b.hide {
		return nil, fs.ErrNotExist
	}
	return b.LocalFS.Stat(ctx, path)
}

func TestInstallRefusesWhenTheDispatcherIsNotThereToRun(t *testing.T) {
	e := newAgy(t)
	dispatcher := filepath.Join(e.a.DataDir, agy.DispatchSH)
	e.a.FS = blindFS{LocalFS: e.a.FS, hide: dispatcher}
	if _, err := e.a.InstallAt(e.ctx, e.home); err == nil || !strings.Contains(err.Error(), "missing or not executable") || !strings.Contains(err.Error(), dispatcher) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(agy.HooksPath(e.home)); !os.IsNotExist(err) {
		t.Fatal("hooks.json must not point agy at a dispatcher that cannot run")
	}
}

func TestInstallRestoresTheExecuteBitOnAnUnchangedDispatcher(t *testing.T) {
	e := newAgy(t)
	if _, err := e.a.InstallAt(e.ctx, e.home); err != nil {
		t.Fatal(err)
	}
	dispatcher := filepath.Join(e.a.DataDir, agy.DispatchSH)
	if err := os.Chmod(dispatcher, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.InstallAt(e.ctx, e.home); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(dispatcher); err != nil || st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("mode = %v err = %v", st.Mode(), err)
	}
}
