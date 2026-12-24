//go:build unix

package mgr_test

import (
	"context"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/remotelab"
)

type labHooks struct {
	mu        sync.Mutex
	connected int
	removed   int
	forgot    int
}

func (h *labHooks) IsSharedHost(context.Context, string) bool    { return false }
func (h *labHooks) HostChanged(context.Context, ports.HostFence) {}
func (h *labHooks) HostConnected(ctx context.Context, _ string) {
	h.mu.Lock()
	h.connected++
	h.mu.Unlock()
	<-ctx.Done()
}
func (h *labHooks) ForgetHostObservations(context.Context, string) {
	h.mu.Lock()
	h.forgot++
	h.mu.Unlock()
}
func (h *labHooks) HostRemoved(context.Context, string) {
	h.mu.Lock()
	h.removed++
	h.mu.Unlock()
}
func (h *labHooks) SetLocalHerdrConnected(bool) {}
func (h *labHooks) connectedCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.connected
}

type labRig struct {
	lab  *remotelab.Lab
	auth *hostauth.Manager
	exec ports.HostExecPort
	mgr  *mgr.Manager
	hook *labHooks
}

func newLabRig(t *testing.T, ping time.Duration) *labRig {
	t.Helper()
	lab := remotelab.Start(t)
	auth := hostauth.New(t.TempDir(), hostauth.Hooks{})
	execPort := hostexec.New(hostexec.Config{LocalGeneration: auth.LocalGeneration(), Resolve: auth.Resolve})
	auth.SetExec(execPort)
	hook := &labHooks{}
	slug := "lab" + strconv.FormatInt(time.Now().UnixNano()%1000000007, 36)
	m, err := mgr.New(mgr.Config{
		Auth: auth, Exec: execPort, SSH: hostexec.SSH{}, Slug: slug, HasSlug: true, Hooks: hook,
		Local:  herdr.NewClient(lab.HomePath("none.sock")),
		Timing: mgr.Timing{PingInterval: ping, BackoffMin: 100 * time.Millisecond, BackoffMax: 300 * time.Millisecond, MasterUpTimeout: 10 * time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		m.Shutdown()
		<-done
		_ = os.RemoveAll(hosts.ShortDir(slug, true))
	})
	return &labRig{lab: lab, auth: auth, exec: execPort, mgr: m, hook: hook}
}

func (r *labRig) waitStatus(t *testing.T, what string, want bool) {
	t.Helper()
	deadline := time.Now().Add(40 * time.Second)
	for {
		if st, ok := r.mgr.StatusOf(remotelab.HostName); ok && st.Connected == want {
			return
		}
		if time.Now().After(deadline) {
			st, _ := r.mgr.StatusOf(remotelab.HostName)
			t.Fatalf("timed out waiting for %s: %+v", what, st)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (r *labRig) waitConnectedCount(t *testing.T, want int, after string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := r.hook.connectedCount()
		if got == want {
			return
		}
		if got > want || time.Now().After(deadline) {
			t.Fatalf("HostConnected ran %d times after %s, want %d", got, after, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestLabHostConnectsThroughARealSSHDAndPingsTheFakeHerdr(t *testing.T) {
	rig := newLabRig(t, 200*time.Millisecond)
	rig.mgr.Apply([]hosts.HostCfg{rig.lab.HostCfg()})
	rig.waitStatus(t, "connected", true)
	pong, err := rig.mgr.Client(remotelab.HostName).Ping()
	if err != nil || pong.Protocol != 22 {
		t.Fatalf("ping over the forwarded socket: %+v %v", pong, err)
	}
	fence, err := rig.auth.Fence(context.Background(), remotelab.HostName)
	if err != nil || fence == nil {
		t.Fatalf("fence: %v %v", fence, err)
	}
	home, err := rig.auth.Home(context.Background(), *fence)
	if err != nil || home != rig.lab.Home {
		t.Fatalf("remote HOME = %q (%v), want the lab home %q", home, err, rig.lab.Home)
	}
}

func TestLabHostDropsWhenSSHDDiesAndReconnectsWhenItReturns(t *testing.T) {
	rig := newLabRig(t, 200*time.Millisecond)
	rig.mgr.Apply([]hosts.HostCfg{rig.lab.HostCfg()})
	rig.waitStatus(t, "connected", true)
	rig.waitConnectedCount(t, 1, "the first connect")
	rig.lab.StopSSHD()
	rig.waitStatus(t, "disconnected after sshd died", false)
	st, _ := rig.mgr.StatusOf(remotelab.HostName)
	if st.DisconnectedSince == "" || st.Error == "" {
		t.Fatalf("a dropped host must carry disconnected_since and an error: %+v", st)
	}
	if _, err := rig.mgr.Client(remotelab.HostName).Ping(); err == nil {
		t.Fatal("the forwarded socket still answers after the ssh master is gone")
	}
	rig.lab.StartSSHD()
	rig.waitStatus(t, "reconnected", true)
	rig.waitConnectedCount(t, 2, "the reconnect (the post-connect replay must run again)")
	if _, err := rig.mgr.Client(remotelab.HostName).Ping(); err != nil {
		t.Fatalf("ping after the reconnect: %v", err)
	}
}

func TestLabOldFenceCannotTouchTheHostAfterItIsReplaced(t *testing.T) {
	rig := newLabRig(t, time.Hour)
	rig.mgr.Apply([]hosts.HostCfg{rig.lab.HostCfg()})
	rig.waitStatus(t, "connected", true)
	ctx := context.Background()
	old, err := rig.auth.Fence(ctx, remotelab.HostName)
	if err != nil || old == nil {
		t.Fatalf("fence: %v %v", old, err)
	}
	marker := rig.lab.HomePath("old-fence-ran")
	if res, err := rig.exec.Exec(ctx, *old, "touch "+hosts.SHQuote(marker), nil); err != nil || res.ExitCode != 0 {
		t.Fatalf("the current fence must run: %+v %v", res, err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatalf("the current fence did not run: %v", err)
	}
	next := rig.lab.HostCfg()
	next.SSHOpts = append(next.SSHOpts, "-o", "ServerAliveInterval=20")
	if changed := rig.mgr.Apply([]hosts.HostCfg{next}); len(changed) != 1 {
		t.Fatalf("changing the ssh options must replace the host connection, changed=%v", changed)
	}
	rig.waitStatus(t, "reconnected on the new generation", true)
	cur, err := rig.auth.Fence(ctx, remotelab.HostName)
	if err != nil || cur == nil || cur.Generation == old.Generation {
		t.Fatalf("a replaced host must get a new generation: old=%+v cur=%+v %v", old, cur, err)
	}
	if _, err := rig.exec.Exec(ctx, *old, "touch "+hosts.SHQuote(marker), nil); err == nil {
		t.Fatal("the old fence ran a command on the replaced host")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the old fence left a mark on the new host")
	}
	if ran, err := rig.auth.RunIfCurrent(ctx, *old, func(context.Context) error { t.Error("old fence ran its callback"); return nil }); ran || err != nil {
		t.Fatalf("RunIfCurrent(old) = %v, %v", ran, err)
	}
	if res, err := rig.exec.Exec(ctx, *cur, "touch "+hosts.SHQuote(marker), nil); err != nil || res.ExitCode != 0 {
		t.Fatalf("the new fence must run: %+v %v", res, err)
	}
}
