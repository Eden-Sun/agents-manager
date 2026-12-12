package quota

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const oldRefreshExpiry = int64(1_000_000)

type fakeUnameEnv struct {
	bin     string
	withPy  bool
	osName  string
	oldPath string
}

func newFakeUnameEnv(t *testing.T, withPython bool) *fakeUnameEnv {
	t.Helper()
	e := &fakeUnameEnv{bin: t.TempDir(), withPy: withPython, oldPath: os.Getenv("PATH")}
	e.setOS(t, "Linux")
	if !withPython {
		for _, tool := range []string{"stat", "jq"} {
			if p, err := exec.LookPath(tool); err == nil {
				if err := os.Symlink(p, filepath.Join(e.bin, tool)); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	return e
}

func (e *fakeUnameEnv) setOS(t *testing.T, name string) {
	t.Helper()
	e.osName = name
	body := "#!/bin/sh\necho " + name + "\n"
	if err := os.WriteFile(filepath.Join(e.bin, "uname"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (e *fakeUnameEnv) env() []string {
	path := e.bin
	if e.withPy {
		path = e.bin + string(os.PathListSeparator) + e.oldPath
	}
	return []string{"PATH=" + path, "HOME=" + e.bin}
}

func (e *fakeUnameEnv) run(t *testing.T, script string) string {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = e.env()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("script: %v\nstderr: %s", err, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("script wrote to stderr: %s", stderr.String())
	}
	return stdout.String()
}

func writeOldCredFile(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".credentials.json")
	writeCred(t, path, credBody(oldRefreshExpiry), time.Unix(1_600_000_000, 0))
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(st.ModTime().UnixNano())
}

func TestDarwinBatchScriptAnswersNoneWithoutReadingTheFileOnBothPaths(t *testing.T) {
	t.Parallel()
	for _, withPython := range []bool{true, false} {
		name := map[bool]string{true: "python3", false: "shell"}[withPython]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			oldDir := filepath.Join(root, "old")
			keepDir := filepath.Join(root, "keep")
			mtOld := writeOldCredFile(t, oldDir)
			mtKeep := writeOldCredFile(t, keepDir)
			dirs := map[string]string{"ccold": oldDir, "cckeep": keepDir, "ccgone": filepath.Join(root, "gone")}
			storedExpiry := oldRefreshExpiry
			prev := map[string]AccountCredCache{
				"cckeep": {Mtime: &mtKeep, ExpiresAt: &storedExpiry},
				"ccold":  {Mtime: &mtOld, ExpiresAt: &storedExpiry},
			}
			script := BuildRemoteBatchScript(dirs, prev, false)
			e := newFakeUnameEnv(t, withPython)

			e.setOS(t, "Darwin")
			out := e.run(t, script)
			wantSorted := []string{"ccgone\t\tNONE", "cckeep\t\tNONE", "ccold\t\tNONE"}
			gotLines := strings.Split(strings.TrimSpace(out), "\n")
			if !reflect.DeepEqual(gotLines, wantSorted) {
				t.Fatalf("darwin output = %q, want lines %q", out, wantSorted)
			}
			parsed, ok := ParseRemoteBatchOutput(out, dirs, prev)
			if !ok {
				t.Fatalf("output not parsed: %q", out)
			}
			for acc, c := range parsed {
				if c.ExpiresAt != nil || c.Mtime != nil {
					t.Fatalf("%s kept a cached value on darwin: %+v", acc, c)
				}
			}
		})
	}
}

func TestLinuxBatchScriptStillReadsSetAndKeepOnBothPaths(t *testing.T) {
	t.Parallel()
	for _, withPython := range []bool{true, false} {
		name := map[bool]string{true: "python3", false: "shell"}[withPython]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !withPython {
				if _, err := exec.LookPath("jq"); err != nil {
					t.Skip("jq is required for the shell SET path")
				}
			}
			root := t.TempDir()
			setDir := filepath.Join(root, "set")
			keepDir := filepath.Join(root, "keep")
			mtSet := writeOldCredFile(t, setDir)
			mtKeep := writeOldCredFile(t, keepDir)
			if !withPython {
				mtSet = strings.TrimSuffix(mtSet, "000000000")
				mtKeep = strings.TrimSuffix(mtKeep, "000000000")
			}
			dirs := map[string]string{"ccset": setDir, "cckeep": keepDir}
			stored := int64(42)
			prev := map[string]AccountCredCache{"cckeep": {Mtime: &mtKeep, ExpiresAt: &stored}}
			e := newFakeUnameEnv(t, withPython)
			out := e.run(t, BuildRemoteBatchScript(dirs, prev, false))
			parsed, ok := ParseRemoteBatchOutput(out, dirs, prev)
			if !ok {
				t.Fatalf("output not parsed: %q", out)
			}
			want := map[string]AccountCredCache{
				"ccset":  {Mtime: &mtSet, ExpiresAt: ptrInt(oldRefreshExpiry)},
				"cckeep": {Mtime: &mtKeep, ExpiresAt: ptrInt(42)},
			}
			if !reflect.DeepEqual(parsed, want) {
				t.Fatalf("linux parsed = %+v, want %+v\nraw: %q", parsed, want, out)
			}
		})
	}
}

type scriptExec struct {
	e     *fakeUnameEnv
	calls int
}

func (s *scriptExec) PortMode() ports.Mode { return ports.ModeLive }

func (s *scriptExec) Exec(_ context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	s.calls++
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = s.e.env()
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return ports.ExecResult{Stdout: stdout.String(), ExitCode: 1}, nil
	}
	return ports.ExecResult{Stdout: stdout.String()}, nil
}

func (s *scriptExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, os.FileMode) error {
	return errors.New("not used")
}

func (s *scriptExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("not used")
}

func TestRemoteExpiryFollowsTheHostOSThroughTheRealScriptAndPush(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "cfg")
	writeOldCredFile(t, dir)
	e := newFakeUnameEnv(t, true)
	runner := &scriptExec{e: e}
	l, push, emit := newExpiryHarness(&fakeFences{current: true}, runner, map[string]string{"ccold": dir}, nil)
	ctx := context.Background()
	const host = "remote1"

	l.RefreshHost(ctx, host)
	if got := l.Expiries(host); !reflect.DeepEqual(got, map[string]int64{"ccold": oldRefreshExpiry}) {
		t.Fatalf("linux: expiries = %v, want the really expired value kept", got)
	}
	if want := []pushCall{{"spawn", host, "ccold", "expired", oldRefreshExpiry}}; !reflect.DeepEqual(push.calls, want) {
		t.Fatalf("linux: pushes = %+v, want %+v", push.calls, want)
	}

	e.setOS(t, "Darwin")
	push.calls = nil
	l.RefreshHostOnProbe(ctx, host)
	if got := l.Expiries(host); len(got) != 0 {
		t.Fatalf("darwin: expiries = %v, want none (stored value must disappear even though the mtime is unchanged)", got)
	}
	for _, c := range push.calls {
		if c.kind == "spawn" {
			t.Fatalf("darwin: a login-expiry push was spawned: %+v", push.calls)
		}
	}
	if want := []pushCall{{kind: "clear", host: host, account: "ccold"}}; !reflect.DeepEqual(push.calls, want) {
		t.Fatalf("darwin: pushes = %+v, want %+v", push.calls, want)
	}
	if emit.n != 2 {
		t.Fatalf("emits = %d, want 2 (set then cleared)", emit.n)
	}
	cached := l.cachedAccounts(host)
	if c := cached["ccold"]; c.ExpiresAt != nil || c.Mtime != nil {
		t.Fatalf("darwin: cache still holds %+v", c)
	}

	push.calls = nil
	l.RefreshHostOnProbe(ctx, host)
	for _, c := range push.calls {
		if c.kind == "spawn" {
			t.Fatalf("darwin second poll: spawned %+v", push.calls)
		}
	}
	if got := l.Expiries(host); len(got) != 0 {
		t.Fatalf("darwin second poll: expiries = %v", got)
	}
}

func TestLocalExpiryIgnoresTheFileWhenTheDaemonRunsOnMacOS(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		goos      string
		wantState map[string]int64
		wantSpawn bool
	}{
		{"darwin", map[string]int64{}, false},
		{"linux", map[string]int64{"ccold": oldRefreshExpiry}, true},
	} {
		t.Run(tc.goos, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "cfg")
			writeOldCredFile(t, dir)
			l, push, _ := newExpiryHarness(&fakeFences{current: true}, &fakeExec{}, map[string]string{"ccold": dir}, nil)
			l.goos = tc.goos
			l.RefreshHost(context.Background(), hosts.LocalHost)
			if got := l.Expiries(hosts.LocalHost); !reflect.DeepEqual(got, tc.wantState) {
				t.Fatalf("expiries = %v, want %v", got, tc.wantState)
			}
			spawned := false
			for _, c := range push.calls {
				if c.kind == "spawn" {
					spawned = true
				}
			}
			if spawned != tc.wantSpawn {
				t.Fatalf("spawned = %v, want %v (%+v)", spawned, tc.wantSpawn, push.calls)
			}
		})
	}
}
