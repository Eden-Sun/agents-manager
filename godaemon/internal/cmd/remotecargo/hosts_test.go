package remotecargo

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestQueueOrderPrefersShortestQueueAndKeepsConfigOrderOnTies(t *testing.T) {
	t.Parallel()
	got := queueOrder([]busyWait{{0, 2}, {1, 0}, {2, 0}})
	if !slices.Equal(got, []int{1, 2, 0}) {
		t.Fatalf("queueOrder = %v", got)
	}
	if got := queueOrder([]busyWait{{0, 1}, {1, 1}}); !slices.Equal(got, []int{0, 1}) {
		t.Fatalf("tie order = %v", got)
	}
}

func TestLocalMaxLoadPrefersConfigThenCheckMaxLoadThenCores(t *testing.T) {
	t.Parallel()
	if got := localMaxLoad(remoteCfg{MaxLoad: 3}, "9"); got != 3 {
		t.Fatalf("config must win: %v", got)
	}
	if got := localMaxLoad(remoteCfg{}, " 7.5 "); got != 7.5 {
		t.Fatalf("CHECK_MAX_LOAD must win over cores: %v", got)
	}
	want := float64(runtime.NumCPU()) * 1.25
	if got := localMaxLoad(remoteCfg{}, "nope"); got != want {
		t.Fatalf("fallback = %v, want %v", got, want)
	}
}

func TestLocalShellRunsInHomeWithACleanEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AM_BOT_ID", "leak")
	c, err := localShell("pwd")
	if err != nil {
		t.Fatal(err)
	}
	if c.Dir != home || !c.NewGroup {
		t.Fatalf("command = %+v", c)
	}
	for _, kv := range c.Env {
		if bytes.HasPrefix([]byte(kv), []byte("AM_BOT_ID=")) {
			t.Fatalf("AM_BOT_ID must not reach the local shell: %v", c.Env)
		}
	}
	if !slices.Contains(c.Env, "PATH="+localPath) {
		t.Fatalf("PATH must be the sshd-like one: %v", c.Env)
	}
}

func quietLoadavg(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "loadavg")
	if err := os.WriteFile(file, []byte("0.10 0.10 0.10 1/1 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := defaultLoadavg
	defaultLoadavg = file
	t.Cleanup(func() { defaultLoadavg = old })
	return file
}

func localGuardHost(t *testing.T) (remoteCfg, string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	quietLoadavg(t)
	cwd := filepath.Join(home, "ws")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "remote-root")
	r := remoteCfg{Host: "local", RemoteRoot: root, MaxConcurrent: 1, CargoJobs: 2, MaxSharedGB: 20, SharedIdleHours: 3, MaxSharedDirs: 12, SSHPort: 22, TestThreads: 8, TimeoutSecs: 720}
	return r, cwd, root
}

func TestAcquireLocalGuardHandsOutPrivateDirAndSharedTarget(t *testing.T) {
	r, cwd, root := localGuardHost(t)
	h := hostEnv{starter: osStarter{}}
	ctl := newDeadline(0)
	i, l, err := acquire(h, []remoteCfg{r}, cwd, ctl)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer func() { _, _ = l.finish() }()
	if i != 0 {
		t.Fatalf("index = %d", i)
	}
	if filepath.Dir(filepath.Dir(l.hs.Dir)) != root {
		t.Fatalf("dir %q is not under the remote root %q", l.hs.Dir, root)
	}
	if l.hs.Token != l.token {
		t.Fatalf("token mismatch")
	}
}

func TestAcquireWhenSlotIsHeldReportsBusyForTrialAndQueuesOnSingleHost(t *testing.T) {
	r, cwd, _ := localGuardHost(t)
	h := hostEnv{starter: osStarter{}}
	first, held, err := acquire(h, []remoteCfg{r}, cwd, newDeadline(0))
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	defer func() { _, _ = held.finish() }()
	_ = first
	adm := tryAdmission(r, "")
	_, err = openLease(h, r, cwd, adm, newDeadline(0))
	var b busyError
	if !errors.As(err, &b) {
		t.Fatalf("trial on a held slot must be busy, got %v", err)
	}
}
