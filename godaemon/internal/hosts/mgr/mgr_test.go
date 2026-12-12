//go:build unix

package mgr

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const fakeSSH = `#!/bin/sh
fwd=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-L" ]; then fwd="$a"; fi
  prev="$a"
done
case " $* " in
  *" -N "*)
    AM_MGR_HELPER=master AM_MGR_FWD="$fwd" exec "$AM_MGR_TEST_BIN" -test.run='^TestMgrHelperSSHMaster$' ;;
esac
case "$*" in
  *"-O "*)
    if [ -n "$AM_MGR_SSH_LOG" ]; then echo "$*" >> "$AM_MGR_SSH_LOG"; fi
    if [ -n "$AM_MGR_FWD_DIR" ]; then
      key=$(printf '%s' "$fwd" | tr ':' '_')
      case "$*" in
        *"-O forward "*)
          AM_MGR_HELPER=forward AM_MGR_FWD="$fwd" AM_MGR_READY="$AM_MGR_FWD_DIR/$key.ready" "$AM_MGR_TEST_BIN" -test.run='^TestMgrHelperForward$' </dev/null >/dev/null 2>&1 &
          echo $! > "$AM_MGR_FWD_DIR/$key.pid"
          i=0
          while [ ! -e "$AM_MGR_FWD_DIR/$key.ready" ]; do
            i=$((i+1)); if [ $i -gt 200 ]; then exit 255; fi
            sleep 0.05
          done ;;
        *"-O cancel "*)
          if [ -f "$AM_MGR_FWD_DIR/$key.pid" ]; then kill "$(cat "$AM_MGR_FWD_DIR/$key.pid")"; fi
          rm -f "$AM_MGR_FWD_DIR/$key.pid" "$AM_MGR_FWD_DIR/$key.ready" ;;
        *"-O exit "*)
          for f in "$AM_MGR_FWD_DIR"/*.pid; do
            if [ -f "$f" ]; then kill "$(cat "$f")"; rm -f "$f"; fi
          done ;;
      esac
    fi
    exit 0 ;;
  *"/bin/sh -s"*)
    cat >/dev/null
    if [ -n "$AM_MGR_SESSION_FAIL" ]; then echo "herdr missing" >&2; exit 255; fi
    printf 'AM_HOME=/home/u\nAM_SSH_CONNECTION=100.64.0.9 50000 100.64.0.2 22\nAM_MODE=test\nAM_SOCK=%s\nAM_OK=1\n' "$AM_MGR_REMOTE_SOCK"
    exit 0 ;;
esac
exit 255
`

func TestMgrHelperSSHMaster(t *testing.T) {
	if os.Getenv("AM_MGR_HELPER") != "master" {
		t.Skip("helper process only")
	}
	local, _, _ := strings.Cut(os.Getenv("AM_MGR_FWD"), ":")
	_ = os.Remove(local)
	ln, err := net.Listen("unix", local)
	if err != nil {
		t.Fatal(err)
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		if p := os.Getenv("AM_MGR_CONN_LOG"); p != "" {
			f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err == nil {
				_, _ = f.WriteString("conn\n")
				_ = f.Close()
			}
		}
		go servePing(conn)
	}
}

func servePing(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if json.Unmarshal([]byte(line), &req) != nil {
		return
	}
	b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"version": "0.9.1", "protocol": 22}})
	_, _ = conn.Write(append(b, '\n'))
}

type recorder struct {
	mu        sync.Mutex
	changed   int
	connected int
	forgot    int
	removed   int
	local     []bool
}

func (r *recorder) IsSharedHost(context.Context, string) bool { return false }
func (r *recorder) HostChanged(context.Context, ports.HostFence) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.changed++
}
func (r *recorder) HostConnected(ctx context.Context, _ string) {
	r.mu.Lock()
	r.connected++
	r.mu.Unlock()
	<-ctx.Done()
}
func (r *recorder) ForgetHostObservations(context.Context, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forgot++
}
func (r *recorder) HostRemoved(context.Context, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removed++
}
func (r *recorder) SetLocalHerdrConnected(ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.local = append(r.local, ok)
}

func (r *recorder) count(f func(*recorder) int) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return f(r)
}

func serveLocalPing(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mgrl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "local.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go servePing(conn)
		}
	}()
	return sock
}

func newTestManagerNoLoop(t *testing.T) (*Manager, *recorder) {
	return newTestManagerWith(t, false, serveLocalPing(t), false)
}

func newTestManager(t *testing.T, sessionFail bool, local string) (*Manager, *recorder) {
	return newTestManagerWith(t, sessionFail, local, true)
}

func newTestManagerWith(t *testing.T, sessionFail bool, local string, loop bool) (*Manager, *recorder) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(fakeSSH), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AM_MGR_TEST_BIN", os.Args[0])
	t.Setenv("AM_MGR_REMOTE_SOCK", "/home/u/.config/herdr/sessions/s/herdr.sock")
	if sessionFail {
		t.Setenv("AM_MGR_SESSION_FAIL", "1")
	} else {
		t.Setenv("AM_MGR_SESSION_FAIL", "")
	}
	slug := "t" + strconv.FormatInt(time.Now().UnixNano()%1000000007, 36)
	rec := &recorder{}
	auth := hostauth.New(t.TempDir(), hostauth.Hooks{})
	execPort := hostexec.New(hostexec.Config{LocalGeneration: auth.LocalGeneration(), Resolve: auth.Resolve})
	auth.SetExec(execPort)
	m, err := New(Config{
		Auth:    auth,
		Exec:    execPort,
		SSH:     hostexec.SSH{},
		Local:   herdr.NewClient(local),
		Slug:    slug,
		HasSlug: true,
		Hooks:   rec,
		Timing:  Timing{PingInterval: time.Hour, BackoffMin: 50 * time.Millisecond, BackoffMax: 100 * time.Millisecond, MasterUpTimeout: 5 * time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	joined := make(chan struct{})
	if loop {
		go func() {
			m.Run(ctx)
			close(joined)
		}()
	} else {
		close(joined)
	}
	t.Cleanup(func() {
		cancel()
		m.Shutdown()
		<-joined
		os.RemoveAll(hosts.ShortDir(slug, true))
	})
	return m, rec
}

func gpuCfg() hosts.HostCfg {
	return hosts.HostCfg{Name: "gpu", SSH: "gpu.invalid", SSHPort: 22, HerdrSession: "s"}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestApplyConnectsThroughTheMasterAndPublishes(t *testing.T) {
	m, rec := newTestManager(t, false, serveLocalPing(t))
	m.Apply([]hosts.HostCfg{gpuCfg()})
	waitFor(t, "connected", func() bool {
		st, ok := m.StatusOf("gpu")
		return ok && st.Connected
	})
	if m.Client("gpu") == nil {
		t.Fatal("connected host must expose its herdr client")
	}
	waitFor(t, "post-connect hook", func() bool { return rec.count(func(r *recorder) int { return r.connected }) == 1 })
	if rec.count(func(r *recorder) int { return r.changed }) == 0 {
		t.Fatal("host_changed must be published on connect")
	}
}

func TestAFailedSessionReportsTheErrorAndKeepsRetrying(t *testing.T) {
	m, _ := newTestManager(t, true, serveLocalPing(t))
	m.Apply([]hosts.HostCfg{gpuCfg()})
	waitFor(t, "error", func() bool {
		st, ok := m.StatusOf("gpu")
		return ok && strings.Contains(st.Error, "herdr missing")
	})
	st, _ := m.StatusOf("gpu")
	if st.Connected || st.DisconnectedSince == "" {
		t.Fatalf("status = %+v", st)
	}
}

func TestRemoveStopsTheRunAndFiresHostRemoved(t *testing.T) {
	m, rec := newTestManager(t, false, serveLocalPing(t))
	m.Apply([]hosts.HostCfg{gpuCfg()})
	waitFor(t, "connected", func() bool {
		st, _ := m.StatusOf("gpu")
		return st.Connected
	})
	if !m.Remove("gpu") {
		t.Fatal("remove must report success")
	}
	if rec.count(func(r *recorder) int { return r.removed }) != 1 {
		t.Fatal("host_removed must fire once")
	}
	if _, ok := m.StatusOf("gpu"); ok || m.Client("gpu") != nil {
		t.Fatal("removed host must have no run and no client")
	}
	if _, err := os.Stat(m.ctlPath("gpu")); err == nil {
		t.Fatal("removing must tear the ssh master down")
	}
}

func TestChangingAHostRetiresTheOldFenceAndForgetsItsObservations(t *testing.T) {
	m, rec := newTestManager(t, false, serveLocalPing(t))
	m.Apply([]hosts.HostCfg{gpuCfg()})
	old, err := m.Authority().Fence(context.Background(), "gpu")
	if err != nil || old == nil {
		t.Fatalf("fence: %v %v", old, err)
	}
	changed := gpuCfg()
	changed.SSH = "gpu2.invalid"
	if got := m.Apply([]hosts.HostCfg{changed}); len(got) != 1 || got[0] != "gpu" {
		t.Fatalf("changed = %v", got)
	}
	if rec.count(func(r *recorder) int { return r.forgot }) != 1 {
		t.Fatal("replacing a host must forget what was observed through the old connection")
	}
	if ok, _ := m.Authority().IsCurrent(context.Background(), *old); ok {
		t.Fatal("old fence must not stay current after the host was repointed")
	}
}

func TestReconnectBumpsTheGenerationAndStalesTheOldFence(t *testing.T) {
	m, _ := newTestManager(t, false, serveLocalPing(t))
	m.Apply([]hosts.HostCfg{gpuCfg()})
	waitFor(t, "connected", func() bool {
		st, _ := m.StatusOf("gpu")
		return st.Connected
	})
	old, err := m.Authority().Fence(context.Background(), "gpu")
	if err != nil || old == nil {
		t.Fatalf("fence: %v %v", old, err)
	}
	connected, errMsg, ok := m.Reconnect(context.Background(), "gpu")
	if !ok || !connected {
		t.Fatalf("reconnect: connected=%v err=%q ok=%v", connected, errMsg, ok)
	}
	if cur, _ := m.Authority().IsCurrent(context.Background(), *old); cur {
		t.Fatal("reconnect must stale the old generation")
	}
}

func TestLocalReconnectReportsALocalPingFailure(t *testing.T) {
	m, rec := newTestManager(t, false, filepath.Join(t.TempDir(), "missing.sock"))
	connected, errMsg, ok := m.Reconnect(context.Background(), "local")
	if !ok || connected || errMsg != "local herdr ping failed" {
		t.Fatalf("connected=%v err=%q ok=%v", connected, errMsg, ok)
	}
	if rec.count(func(r *recorder) int { return len(r.local) }) != 1 {
		t.Fatal("local reconnect must report the herdr state once")
	}
}

func TestControlForwardNeedsAMasterExceptForCancel(t *testing.T) {
	m, _ := newTestManager(t, false, serveLocalPing(t))
	m.Apply([]hosts.HostCfg{gpuCfg()})
	if err := m.ControlForward(context.Background(), "gpu", "forward", 1, 2); err == nil || !strings.Contains(err.Error(), "has no SSH master") {
		t.Fatalf("forward without master: %v", err)
	}
	if err := m.ControlForward(context.Background(), "gpu", "cancel", 1, 2); err != nil {
		t.Fatalf("cancel without master must succeed: %v", err)
	}
}

func TestAHostsEntryNamedLocalNeverReplacesTheLocalConnection(t *testing.T) {
	m, _ := newTestManager(t, false, serveLocalPing(t))
	before, _ := m.Authority().Fence(context.Background(), hosts.LocalHost)
	if got := m.Apply([]hosts.HostCfg{{Name: hosts.LocalHost, SSH: "x.invalid", HerdrSession: "s", SSHPort: 22}}); len(got) != 0 {
		t.Fatalf("changed = %v", got)
	}
	after, _ := m.Authority().Fence(context.Background(), hosts.LocalHost)
	if before == nil || after == nil || before.Generation != after.Generation {
		t.Fatal("local generation must not change")
	}
	if m.Client(hosts.LocalHost) == nil {
		t.Fatal("local client must survive")
	}
}

func TestReconnectDoesNotReturnAStaleError(t *testing.T) {
	m, _ := newTestManager(t, true, serveLocalPing(t))
	m.Apply([]hosts.HostCfg{gpuCfg()})
	waitFor(t, "error", func() bool {
		st, ok := m.StatusOf("gpu")
		return ok && strings.Contains(st.Error, "herdr missing")
	})
	t.Setenv("AM_MGR_SESSION_FAIL", "")
	connected, errMsg, ok := m.Reconnect(context.Background(), "gpu")
	if !ok || !connected || errMsg != "" {
		t.Fatalf("reconnect after the fault clears: connected=%v err=%q ok=%v", connected, errMsg, ok)
	}
	if st, _ := m.StatusOf("gpu"); st.Error != "" {
		t.Fatalf("the old error must not survive a reconnect: %q", st.Error)
	}
}

func holdAfterSpawnUntilSocketUp(m *Manager, host string) (chan int, chan struct{}) {
	sock := m.localSockPath(host)
	spawned := make(chan int, 1)
	release := make(chan struct{})
	m.afterSpawn = func(pid int) {
		spawned <- pid
		for {
			if _, err := os.Stat(sock); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		<-release
	}
	return spawned, release
}

func cancelRunOf(t *testing.T, m *Manager, host string) {
	t.Helper()
	m.mu.Lock()
	r := m.runs[host]
	m.mu.Unlock()
	if r == nil {
		t.Fatalf("no run for %s", host)
	}
	r.cancel()
}

func TestAStopBetweenSpawnAndSetMasterKillsTheNewMaster(t *testing.T) {
	connLog := filepath.Join(t.TempDir(), "conns")
	t.Setenv("AM_MGR_CONN_LOG", connLog)
	m, _ := newTestManager(t, false, serveLocalPing(t))
	spawned, release := holdAfterSpawnUntilSocketUp(m, "gpu")
	m.Apply([]hosts.HostCfg{gpuCfg()})
	var pid int
	select {
	case pid = <-spawned:
	case <-time.After(10 * time.Second):
		t.Fatal("the master was never spawned")
	}
	cancelRunOf(t, m, "gpu")
	close(release)
	waitFor(t, "the ssh master to be killed", func() bool {
		return syscall.Kill(pid, 0) == syscall.ESRCH
	})
	if b, _ := os.ReadFile(connLog); len(b) != 0 {
		t.Fatalf("a herdr connection reached the master after the stop: %q", b)
	}
}

func TestRemoveDuringSpawnKillsTheNewMaster(t *testing.T) {
	m, _ := newTestManager(t, false, serveLocalPing(t))
	spawned := make(chan int, 1)
	release := make(chan struct{})
	m.afterSpawn = func(pid int) {
		spawned <- pid
		<-release
	}
	m.Apply([]hosts.HostCfg{gpuCfg()})
	var pid int
	select {
	case pid = <-spawned:
	case <-time.After(10 * time.Second):
		t.Fatal("the master was never spawned")
	}
	m.Remove("gpu")
	close(release)
	waitFor(t, "the new ssh master to be killed", func() bool {
		return syscall.Kill(pid, 0) == syscall.ESRCH
	})
}

func TestACancelAfterAPingSucceedsDoesNotConnect(t *testing.T) {
	m, _ := newTestManager(t, false, serveLocalPing(t))
	sock := m.localSockPath("gpu")
	spawned := make(chan int, 1)
	m.afterSpawn = func(pid int) { spawned <- pid }
	m.beforePing = func() {
		for {
			if _, err := os.Stat(sock); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancelRunOf(t, m, "gpu")
	}
	m.Apply([]hosts.HostCfg{gpuCfg()})
	var pid int
	select {
	case pid = <-spawned:
	case <-time.After(10 * time.Second):
		t.Fatal("the master was never spawned")
	}
	waitFor(t, "the ssh master to be killed", func() bool {
		return syscall.Kill(pid, 0) == syscall.ESRCH
	})
	if st, _ := m.StatusOf("gpu"); st.Connected {
		t.Fatal("a canceled run must never be marked connected")
	}
}

func TestKillMasterDoesNotWaitForAHeldStderr(t *testing.T) {
	m, _ := newTestManager(t, false, serveLocalPing(t))
	r := &run{name: "held", cfg: gpuCfg(), client: herdr.NewClient(m.localSockPath("held"))}
	mp, err := hostexec.SSH{Program: "sh"}.StartMaster(context.Background(), "held", []string{"-c", "(sleep 20 &); sleep 20"})
	if err != nil {
		t.Fatal(err)
	}
	r.setMaster(mp)
	started := time.Now()
	m.killMaster(r)
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("killMaster waited %v for a stderr that a grandchild still holds", elapsed)
	}
	if !(&run{master: mp}).masterExited() {
		t.Fatal("the master must be reaped")
	}
}

func TestWaitForReportsTheRunOfAnAppliedHostAndUnknownHostsAreNotOk(t *testing.T) {
	m, _ := newTestManager(t, false, serveLocalPing(t))
	if _, _, ok := m.WaitFor(context.Background(), "gpu"); ok {
		t.Fatal("a host without a run is not ok")
	}
	m.Apply([]hosts.HostCfg{gpuCfg()})
	connected, errMsg, ok := m.WaitFor(context.Background(), "gpu")
	if !ok || !connected || errMsg != "" {
		t.Fatalf("connected=%v err=%q ok=%v", connected, errMsg, ok)
	}
	m.Remove("gpu")
	if _, _, ok := m.WaitFor(context.Background(), "gpu"); ok {
		t.Fatal("a removed host is not ok")
	}
}

func TestWaitForSurfacesTheConnectError(t *testing.T) {
	m, _ := newTestManager(t, true, serveLocalPing(t))
	m.Apply([]hosts.HostCfg{gpuCfg()})
	connected, errMsg, ok := m.WaitFor(context.Background(), "gpu")
	if !ok || connected || !strings.Contains(errMsg, "herdr missing") {
		t.Fatalf("connected=%v err=%q ok=%v", connected, errMsg, ok)
	}
}
