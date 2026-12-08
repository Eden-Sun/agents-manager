package memproc

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeNative struct {
	tree    string
	ok      bool
	treeErr error
	listen  string
	listErr error
	block   bool
	calls   int
}

func (f *fakeNative) ShellTree(context.Context, int32) (string, bool, error) {
	f.calls++
	return f.tree, f.ok, f.treeErr
}

func (f *fakeNative) Listen(ctx context.Context, _ []int32) (string, error) {
	f.calls++
	if f.block {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return f.listen, f.listErr
}

func execCalls(r rig) int {
	n := 0
	for _, e := range r.log.Snapshot() {
		if e.Port == "host_exec" {
			n++
		}
	}
	return n
}

func withBoundary(t *testing.T, d time.Duration) {
	t.Helper()
	prev := listenBoundary
	listenBoundary = d
	t.Cleanup(func() { listenBoundary = prev })
}

func TestLiveShellTreeUsesTheNativeProbeOnlyForThisHost(t *testing.T) {
	r := newRig(t)
	nat := &fakeNative{tree: "100 1 4 bash\n", ok: true}
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec, Native: nat}
	got, err := live.ShellTree(context.Background(), localHost, 100)
	if err != nil || got != "100 1 4 bash\n" {
		t.Fatalf("native shell tree: %q %v", got, err)
	}
	if execCalls(r) != 0 {
		t.Fatal("the local native path must not run ps through host exec")
	}
	r.exec.SetExecResult(psTreeEnv, ports.ExecResult{Stdout: dumpFixture})
	remote := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec, Native: nat}
	if _, err := remote.ShellTree(context.Background(), "remote-box", 100); err == nil {
		t.Fatal("a remote host without a fence must fail through the exec path, not the native one")
	}
}

func TestLiveShellTreeMissingPIDIsAnError(t *testing.T) {
	r := newRig(t)
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec, Native: &fakeNative{ok: false}}
	if _, err := live.ShellTree(context.Background(), localHost, 4242); err == nil {
		t.Fatal("a shell pid that is not in the process table is an error")
	}
}

func TestLiveListenPortsReadsTheNativeTable(t *testing.T) {
	r := newRig(t)
	withBoundary(t, 5*time.Second)
	nat := &fakeNative{listen: "p100\nn127.0.0.1:8080\np100\nn*:3000\n"}
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec, Native: nat}
	ports, ok, err := live.ListenPorts(context.Background(), localHost, []int32{100})
	if err != nil || !ok || len(ports) != 2 || ports[0] != 3000 || ports[1] != 8080 {
		t.Fatalf("ports=%v ok=%v err=%v", ports, ok, err)
	}
	if execCalls(r) != 0 {
		t.Fatal("native listen must not shell out to lsof")
	}
}

func TestLiveListenPortsTenSecondBoundaryIsUnreadableNotEmpty(t *testing.T) {
	r := newRig(t)
	withBoundary(t, 30*time.Millisecond)
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec, Native: &fakeNative{block: true}}
	started := time.Now()
	ports, ok, err := live.ListenPorts(context.Background(), localHost, []int32{100})
	if err != nil || ok || ports != nil {
		t.Fatalf("a probe past the boundary must be unreadable: ports=%v ok=%v err=%v", ports, ok, err)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatalf("the boundary did not bound the probe: %v", time.Since(started))
	}
}

func TestLiveListenPortsNativeFailureIsUnreadable(t *testing.T) {
	r := newRig(t)
	withBoundary(t, 5*time.Second)
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec, Native: &fakeNative{listErr: errors.New("EACCES")}}
	ports, ok, err := live.ListenPorts(context.Background(), localHost, []int32{100})
	if err != nil || ok || ports != nil {
		t.Fatalf("a failed native read is unreadable: ports=%v ok=%v err=%v", ports, ok, err)
	}
}

func TestLiveListenPortsCancelledParentIsAnError(t *testing.T) {
	r := newRig(t)
	withBoundary(t, 5*time.Second)
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec, Native: &fakeNative{block: true}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := live.ListenPorts(ctx, localHost, []int32{100}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled caller must see its own cancellation, got %v", err)
	}
}

func TestLiveListenPortsWithoutANativeProbeStillUsesLsof(t *testing.T) {
	r := newRig(t)
	withBoundary(t, 5*time.Second)
	r.runtime.SetFence(localHost, ports.HostFence{HostID: localHost, Generation: 1})
	r.exec.SetExecResult(lsofListenCmd+"100", ports.ExecResult{Stdout: "p100\nn*:8080\n"})
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec}
	ports, ok, err := live.ListenPorts(context.Background(), localHost, []int32{100})
	if err != nil || !ok || len(ports) != 1 || ports[0] != 8080 {
		t.Fatalf("lsof fallback: %v %v %v", ports, ok, err)
	}
	if execCalls(r) != 1 {
		t.Fatalf("the fallback must run lsof once through host exec, got %d", execCalls(r))
	}
}

func TestLiveListenPortsRemoteHostNeverProbesNatively(t *testing.T) {
	r := newRig(t)
	nat := &fakeNative{listen: "p1\nn127.0.0.1:1\n"}
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec, Native: nat}
	ports, ok, err := live.ListenPorts(context.Background(), "remote-box", []int32{1})
	if err != nil || !ok || ports != nil || nat.calls != 0 {
		t.Fatalf("remote hosts answer empty without probing: %v %v %v calls=%d", ports, ok, err, nat.calls)
	}
}
