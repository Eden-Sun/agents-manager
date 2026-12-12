package remoterollout

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexasync"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const askLine = `{"type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","call_id":"c1","arguments":"{\"questions\":[{\"title\":\"Remote question?\",\"options\":[\"A\",\"B\"]}]}"}}`

type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

type pendingEnv struct {
	*env
	clock *clock
	fence *atomic.Uint64
}

func pendingSetup(t *testing.T) *pendingEnv {
	e := setup(t)
	c := &clock{at: time.Unix(1_000_000, 0)}
	e.exec.out = askLine
	p := &pendingEnv{env: e, clock: c, fence: &atomic.Uint64{}}
	p.fence.Store(1)
	d := e.r.d
	d.Now = c.now
	d.Hosts = fencedHosts{fakeHosts: e.hosts, gen: p.fence}
	e.r = New(d)
	return p
}

type fencedHosts struct {
	*fakeHosts
	gen *atomic.Uint64
}

func (h fencedHosts) Fence(_ context.Context, host string) (ports.HostFence, bool, error) {
	return ports.HostFence{HostID: ports.HostID(host), Generation: h.gen.Load()}, !h.noFence, nil
}

func (h fencedHosts) IsCurrent(context.Context, ports.HostFence) bool { return h.current }

func (p *pendingEnv) pending() ([]codexasync.AsyncQuestion, bool) {
	return p.r.RemotePending(context.Background(), p.bot(), p.run(), "mac-builder-test", "abc")
}

func (p *pendingEnv) reads() int {
	p.exec.mu.Lock()
	defer p.exec.mu.Unlock()
	return len(p.exec.cmds)
}

func titles(qs []codexasync.AsyncQuestion) string {
	var out []string
	for _, q := range qs {
		out = append(out, q.Title+"="+strings.Join(q.Options, "/"))
	}
	return strings.Join(out, ",")
}

func (p *pendingEnv) want(t *testing.T, want string, wantOK bool, reads int) {
	t.Helper()
	qs, ok := p.pending()
	if got := titles(qs); got != want || ok != wantOK || p.reads() != reads {
		t.Fatalf("got %q ok=%v reads=%d, want %q ok=%v reads=%d", got, ok, p.reads(), want, wantOK, reads)
	}
}

func TestRemotePendingReadsTheRolloutOnceAndKeepsItForTwentySeconds(t *testing.T) {
	p := pendingSetup(t)
	p.want(t, "Remote question?=A/B", true, 1)
	p.exec.err = fmt.Errorf("offline")
	p.clock.add(20*time.Second - time.Nanosecond)
	p.want(t, "Remote question?=A/B", true, 1)
	p.clock.add(time.Nanosecond)
	p.want(t, "", false, 2)
	if p.exec.cmds[0] != Script("$HOME/.codex-remote", "abc") {
		t.Fatalf("script = %q", p.exec.cmds[0])
	}
	if !strings.Contains(p.exec.cmds[0], "8388608") {
		t.Fatal("the tail cap is passed to tail.py")
	}
}

func TestConcurrentCallersShareOneRead(t *testing.T) {
	p := pendingSetup(t)
	gate := make(chan struct{})
	p.exec.hook = func(context.Context) { <-gate }
	var wg sync.WaitGroup
	got := make([]string, 4)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			qs, _ := p.pending()
			got[i] = titles(qs)
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(gate)
	wg.Wait()
	for _, g := range got {
		if g != "Remote question?=A/B" {
			t.Fatalf("got %v", got)
		}
	}
	if p.reads() != 1 {
		t.Fatalf("reads = %d", p.reads())
	}
}

func TestOuterDeadlineAndCallerCancellationLeaveNegativeCacheBeforeSSHFinishes(t *testing.T) {
	p := pendingSetup(t)
	s := &pendingSlot{lock: make(chan struct{}, 1)}
	var calls atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	value, ok := p.r.readThrough(ctx, s, func(context.Context) ([]codexasync.AsyncQuestion, bool) {
		time.Sleep(50 * time.Millisecond)
		calls.Add(1)
		time.Sleep(time.Second)
		return []codexasync.AsyncQuestion{}, true
	})
	if value != nil || ok || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("value %v ok %v after %v", value, ok, time.Since(start))
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d", calls.Load())
	}
	if _, ok := p.r.readThrough(context.Background(), s, func(context.Context) ([]codexasync.AsyncQuestion, bool) {
		calls.Add(1)
		return []codexasync.AsyncQuestion{}, true
	}); ok || calls.Load() != 1 {
		t.Fatalf("an outer timeout must back off: ok %v calls %d", ok, calls.Load())
	}

	cancelled := &pendingSlot{lock: make(chan struct{}, 1)}
	cctx, stop := context.WithCancel(context.Background())
	started := make(chan struct{})
	done := make(chan bool)
	opened := p.clock.now()
	go func() {
		_, ok := p.r.readThrough(cctx, cancelled, func(ctx context.Context) ([]codexasync.AsyncQuestion, bool) {
			p.clock.add(time.Second)
			close(started)
			<-ctx.Done()
			return []codexasync.AsyncQuestion{}, true
		})
		done <- ok
	}()
	<-started
	stop()
	if <-done {
		t.Fatal("a cancelled caller reads nothing")
	}
	if !cancelled.set || cancelled.ok || !cancelled.at.Equal(opened) {
		t.Fatalf("the negative entry stays: %+v", cancelled)
	}
	if _, ok := p.r.readThrough(context.Background(), cancelled, func(context.Context) ([]codexasync.AsyncQuestion, bool) {
		t.Fatal("a dropped caller must leave its negative entry")
		return nil, false
	}); ok {
		t.Fatal("negative entry")
	}
}

func TestAWaiterGivesUpAtItsOwnDeadlineWithoutTouchingTheSlot(t *testing.T) {
	p := pendingSetup(t)
	s := &pendingSlot{lock: make(chan struct{}, 1)}
	s.lock <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, ok := p.r.readThrough(ctx, s, func(context.Context) ([]codexasync.AsyncQuestion, bool) {
		t.Fatal("never fetched while another caller holds the slot")
		return nil, false
	}); ok || s.set {
		t.Fatalf("ok %v slot %+v", ok, s)
	}
}

func TestTheExecGetsOneSecondInsideATwoSecondRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := pendingSetup(t)
		var execDeadline, readDeadline time.Time
		var limit int64
		p.exec.hook = func(ctx context.Context) {
			execDeadline, _ = ctx.Deadline()
			limit, _ = ports.ExecOutputLimit(ctx)
		}
		p.r.d.IdentityEnv = func(ctx context.Context, host, name string) (map[string]string, bool) {
			readDeadline, _ = ctx.Deadline()
			return p.ids[host+"/"+name], true
		}
		start := time.Now()
		p.want(t, "Remote question?=A/B", true, 1)
		if want := start.Add(time.Second); !execDeadline.Equal(want) {
			t.Errorf("exec deadline = %v, want %v", execDeadline, want)
		}
		if want := start.Add(2 * time.Second); !readDeadline.Equal(want) {
			t.Errorf("read deadline = %v, want %v", readDeadline, want)
		}
		if limit != int64(TailBytes)+1 {
			t.Fatalf("limit = %d", limit)
		}
	})
}

func TestASlowHostIsCutAtTheDeadlineAndTheTimeoutIsCached(t *testing.T) {
	p := pendingSetup(t)
	p.exec.hook = func(ctx context.Context) { <-ctx.Done() }
	start := time.Now()
	p.want(t, "", false, 1)
	if took := time.Since(start); took < time.Second || took > 2500*time.Millisecond {
		t.Fatalf("took %v", took)
	}
	start = time.Now()
	p.want(t, "", false, 1)
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("the timeout is cached")
	}
}

func TestABadExitTruncatedEmptyOrOversizedTailIsNoneAndCached(t *testing.T) {
	for name, edit := range map[string]func(p *pendingEnv){
		"exit 1":     func(p *pendingEnv) { p.exec.res = ports.ExecResult{ExitCode: 1} },
		"truncated":  func(p *pendingEnv) { p.exec.res = ports.ExecResult{StdoutTruncated: true} },
		"empty":      func(p *pendingEnv) { p.exec.out = "" },
		"oversized":  func(p *pendingEnv) { p.exec.out = strings.Repeat("x", int(TailBytes)+1) },
		"ssh failed": func(p *pendingEnv) { p.exec.err = fmt.Errorf("offline") },
	} {
		t.Run(name, func(t *testing.T) {
			p := pendingSetup(t)
			edit(p)
			p.want(t, "", false, 1)
			p.want(t, "", false, 1)
		})
	}
	p := pendingSetup(t)
	p.exec.out = strings.Repeat(" ", int(TailBytes))
	if _, ok := p.pending(); !ok {
		t.Fatal("exactly the cap is read")
	}
}

func TestTheScriptRunsUnderTheHostsRemotePath(t *testing.T) {
	p := pendingSetup(t)
	p.hosts.remotePath = "/opt/homebrew/bin"
	p.want(t, "Remote question?=A/B", true, 1)
	if !strings.HasSuffix(p.exec.cmds[0], Script("$HOME/.codex-remote", "abc")) || p.exec.cmds[0] == Script("$HOME/.codex-remote", "abc") {
		t.Fatalf("cmd = %q", p.exec.cmds[0])
	}
}

func TestTheCacheIsKeyedByRunSessionAndHostAuthority(t *testing.T) {
	p := pendingSetup(t)
	p.want(t, "Remote question?=A/B", true, 1)
	p.fence.Store(2)
	p.want(t, "Remote question?=A/B", true, 2)
	p.live = "def"
	if _, ok := p.r.RemotePending(context.Background(), p.bot(), p.run(), "mac-builder-test", "def"); !ok || p.reads() != 3 {
		t.Fatalf("a new session reads again: %d", p.reads())
	}
	p.live = "abc"
	p.want(t, "Remote question?=A/B", true, 3)
	p.sqlNow("UPDATE runs SET started_at='2026-02-02T00:00:00.000Z' WHERE id='r'")(context.Background())
	p.want(t, "Remote question?=A/B", true, 4)
}

func TestACachedValueIsDroppedWhenTheRunOrHostMovedSinceTheRead(t *testing.T) {
	p := pendingSetup(t)
	p.want(t, "Remote question?=A/B", true, 1)
	p.hosts.current = false
	p.want(t, "", false, 1)
	p.hosts.current = true
	p.live = "zzz"
	p.want(t, "", false, 1)
	p.live = "abc"
	p.want(t, "Remote question?=A/B", true, 1)
}

func TestTheRunIsCheckedBeforeAndAfterTheExec(t *testing.T) {
	p := pendingSetup(t)
	p.hosts.connected = false
	p.want(t, "", false, 0)
	p = pendingSetup(t)
	p.live = "zzz"
	p.want(t, "", false, 0)
	p = pendingSetup(t)
	p.exec.hook = func(context.Context) { p.live = "zzz" }
	p.want(t, "", false, 1)
	p.live = "abc"
	p.want(t, "", false, 1)
}

func TestAnUnprovenLaunchHomeReadsNothing(t *testing.T) {
	p := pendingSetup(t)
	p.sqlNow(`UPDATE bots SET env_json='{"CODEX_HOME":"/changed"}' WHERE id='b'`)(context.Background())
	p.want(t, "", false, 0)
}

func TestAMalformedSessionOrMissingFenceReadsNothing(t *testing.T) {
	p := pendingSetup(t)
	for _, s := range []string{"", "../abc", "a b", "abc_d"} {
		p.live = s
		if _, ok := p.r.RemotePending(context.Background(), p.bot(), p.run(), "mac-builder-test", s); ok {
			t.Errorf("%q must be refused", s)
		}
	}
	p.live = "abc"
	p.hosts.noFence = true
	p.want(t, "", false, 0)
	if len(p.r.slots) != 0 {
		t.Fatalf("no slot for refused reads: %d", len(p.r.slots))
	}
}

func TestTheSlotTableEvictsStaleIdleSlotsAndRefusesWhenFull(t *testing.T) {
	p := pendingSetup(t)
	for i := range 256 {
		s, ok := p.r.acquire(fmt.Sprintf("k%d", i))
		if !ok {
			t.Fatal(i)
		}
		s.set, s.at = true, p.clock.now()
		p.r.release(s)
	}
	p.want(t, "", false, 0)
	busy, _ := p.r.acquire("k0")
	p.clock.add(20 * time.Second)
	p.want(t, "Remote question?=A/B", true, 1)
	if len(p.r.slots) != 2 {
		t.Fatalf("slots = %d, want the busy one and the new one", len(p.r.slots))
	}
	p.r.release(busy)
	for i := range 256 - 2 {
		s, _ := p.r.acquire(fmt.Sprintf("n%d", i))
		s.set, s.at = true, p.clock.now()
		p.r.release(s)
	}
	locked, _ := p.r.acquire("n0")
	p.r.release(locked)
	locked.lock <- struct{}{}
	p.clock.add(20 * time.Second)
	if _, ok := p.r.acquire("fresh-key"); !ok {
		t.Fatal("stale idle slots make room")
	}
	if _, ok := p.r.slots["n0"]; !ok {
		t.Fatal("a locked slot is kept")
	}
	<-locked.lock
}
