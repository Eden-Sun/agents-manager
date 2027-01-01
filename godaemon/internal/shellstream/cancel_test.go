package shellstream

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func recv[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal(what)
	}
	var zero T
	return zero
}

func (e env) withGates(geom, read *gate) {
	e.src.mu.Lock()
	defer e.src.mu.Unlock()
	e.src.geomGate, e.src.readGate = geom, read
}

func (e env) current(k Key) *entry {
	e.hub.mu.Lock()
	defer e.hub.mu.Unlock()
	return e.hub.entries[k]
}

func TestAnotherWatcherOfTheSameKeyKeepsTheCheckAndTheLoopGoing(t *testing.T) {
	e := newEnv(t, fakeObserve(t, helloThenHang))
	e.src.setScreen("p1", "x")
	g := newGate()
	e.withGates(g, nil)
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	a := e.hub.attach(k)
	b := e.hub.attach(k)
	if joinedFrame(t, a, 3*time.Second) == nil || joinedFrame(t, b, 3*time.Second) == nil {
		t.Fatal("first")
	}
	recv(t, g.entered, "observe 期間要查身分")
	a.sub.leave()
	if a.entry.ctx.Err() != nil || e.current(k) != a.entry {
		t.Fatal("還有人在看就不取消")
	}
	g.pass <- struct{}{}
	if err := recv(t, g.left, "放行"); err != nil {
		t.Fatalf("放行的查詢要成功: %v", err)
	}
	recv(t, g.entered, "迴圈要繼續每秒查身分")
	b.sub.leave()
	if err := recv(t, g.left, "最後一位離開"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	recv(t, a.entry.done, "worker 要結束")
}

func TestAWatcherWhoJoinsAfterTheFirstFrameGetsItFromTheReplay(t *testing.T) {
	e := newEnv(t, fakeObserve(t, helloThenHang))
	e.src.setScreen("p1", "x")
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	a := e.hub.attach(k)
	if nextFrame(t, a.sub, 3*time.Second) == nil {
		t.Fatal("first")
	}
	b := e.hub.attach(k)
	if b.spawn || len(b.replay) != 1 || b.replay[0].Seq != 1 {
		t.Fatalf("晚到的觀看者要從 replay 拿到第一張: spawn=%v replay=%d", b.spawn, len(b.replay))
	}
	a.sub.leave()
	b.sub.leave()
	recv(t, a.entry.done, "worker 要結束")
}

func TestAnImmediateReconnectIsNotDeletedByTheCancelledWorker(t *testing.T) {
	e := newEnv(t, fakeObserve(t, helloThenHang))
	e.src.setScreen("p1", "x")
	g := newGate()
	e.withGates(g, nil)
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	old := e.hub.attach(k)
	if nextFrame(t, old.sub, 3*time.Second) == nil {
		t.Fatal("first")
	}
	recv(t, g.entered, "observe 期間要查身分")
	old.sub.leave()
	fresh := e.hub.attach(k)
	if !fresh.spawn || fresh.entry == old.entry {
		t.Fatal("已取消的登記不能再收新觀看者")
	}
	recv(t, old.entry.done, "舊 worker 要結束")
	if e.current(k) != fresh.entry {
		t.Fatal("舊 worker 不能刪到新的登記")
	}
	if f := nextFrame(t, fresh.sub, 3*time.Second); f == nil || f.Seq != 1 {
		t.Fatalf("新登記照常服務: %#v", f)
	}
	fresh.sub.leave()
	recv(t, fresh.entry.done, "新 worker 要結束")
}

func TestTheLastWatcherLeavingCancelsASnapshotReadInFlight(t *testing.T) {
	e := snapshotOnly(t)
	e.src.setScreen("p1", "x")
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	j := e.hub.attach(k)
	if f := nextFrame(t, j.sub, 3*time.Second); f == nil || snapText(f) != "x" {
		t.Fatalf("first: %#v", f)
	}
	g := newGate()
	e.withGates(nil, g)
	recv(t, g.entered, "下一拍要讀")
	j.sub.leave()
	if err := recv(t, g.left, "最後一位離開要取消在途的讀取"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	recv(t, j.entry.done, "worker 要結束")
	if e.has(k) {
		t.Fatal("登記要拿掉")
	}
	e.src.mu.Lock()
	defer e.src.mu.Unlock()
	if len(e.src.lines) == 0 || e.src.lines[0] != 200 {
		t.Fatalf("快照一次讀 200 行: %v", e.src.lines)
	}
}

func TestABroadcastHoldsSixteenFramesBeforeAWatcherLags(t *testing.T) {
	e := snapshotOnly(t)
	k := Key{Host: "local", PaneID: "w-cap", Cols: 80, Rows: 24}
	en := e.bare(k)
	a := e.hub.join(k)
	e.hub.publish(en, Raw{Full: true})
	for range 15 {
		e.hub.publish(en, Raw{})
	}
	if ev, st, ok := a.sub.poll(); !ok || st != recvEvent || ev.frame.Seq != 1 {
		t.Fatalf("16 幀內不算掉幀: %v %v", st, ok)
	}
	b := e.hub.join(k)
	for range 17 {
		e.hub.publish(en, Raw{})
	}
	if _, st, ok := b.sub.poll(); !ok || st != recvLagged {
		t.Fatalf("第 17 幀擠掉最舊的一幀: %v %v", st, ok)
	}
}

type scripted struct {
	msgs     chan herdr.ObserveMsg
	closed   chan struct{}
	once     sync.Once
	hold     bool
	closing  chan struct{}
	release  chan struct{}
	returned atomic.Bool
}

func newScripted(hold bool) *scripted {
	return &scripted{msgs: make(chan herdr.ObserveMsg), closed: make(chan struct{}), hold: hold, closing: make(chan struct{}, 1), release: make(chan struct{})}
}

func (s *scripted) Next() (herdr.ObserveMsg, bool) {
	select {
	case m, ok := <-s.msgs:
		if !ok {
			s.returned.Store(true)
		}
		return m, ok
	case <-s.closed:
		if s.hold {
			s.closing <- struct{}{}
			<-s.release
		}
		s.returned.Store(true)
		return nil, false
	}
}

func (s *scripted) Close() { s.once.Do(func() { close(s.closed) }) }

type rig struct {
	hub    *Hub
	starts chan *scripted
	sleeps chan time.Duration
	mu     sync.Mutex
	clock  time.Time
	hold   bool
}

func newRig(t *testing.T, allowSleeps int) *rig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := &rig{starts: make(chan *scripted, 64), sleeps: make(chan time.Duration, 64), clock: time.Unix(1_000_000, 0)}
	slept := 0
	src := &fakeSource{program: "unused", screens: map[string]string{"p1": "x"}}
	r.hub = NewHub(Options{
		Source:     src,
		Background: ctx,
		Now: func() time.Time {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.clock
		},
		StartObserve: func(herdr.ObserveCmd) (observer, error) {
			s := newScripted(r.hold)
			r.starts <- s
			return s, nil
		},
		Sleep: func(ctx context.Context, d time.Duration) bool {
			r.sleeps <- d
			if allowSleeps < 0 {
				<-ctx.Done()
				return false
			}
			slept++
			return slept <= allowSleeps
		},
	})
	return r
}

func (r *rig) advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clock = r.clock.Add(d)
}

func full() herdr.ObserveMsg { return herdr.ObserveFrame{Full: true, Width: 80, Height: 24} }

func TestAReplayOverflowFromObserveRestartsIt(t *testing.T) {
	r := newRig(t, 1)
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	j := r.hub.attach(k)
	first := recv(t, r.starts, "第一次 observe")
	first.msgs <- full()
	for i := range 1024 {
		select {
		case first.msgs <- herdr.ObserveFrame{Width: 80, Height: 24, Bytes: []byte("d")}:
		case <-first.closed:
			t.Fatalf("第 %d 幀就重開了", i+2)
		}
	}
	recv(t, first.closed, "回放超過 1024 幀要關掉這趟 observe")
	if d := recv(t, r.sleeps, "重開前退避"); d != 200*time.Millisecond {
		t.Fatalf("第一次退避 200ms: %v", d)
	}
	recv(t, r.starts, "要重開 observe")
	j.sub.leave()
	recv(t, j.entry.done, "worker 要結束")
}

func TestTheRestartBackoffDoublesCapsAndResetsAfterALongRun(t *testing.T) {
	lives := []time.Duration{0, 0, 0, 0, 0, 0, 0, 5 * time.Second, 5*time.Second - time.Nanosecond, 0}
	r := newRig(t, len(lives)-1)
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	j := r.hub.attach(k)
	var got []time.Duration
	for _, life := range lives {
		s := recv(t, r.starts, "observe")
		s.msgs <- full()
		if f := nextFrame(t, j.sub, 5*time.Second); f == nil {
			t.Fatal("frame")
		}
		r.advance(life)
		close(s.msgs)
		got = append(got, recv(t, r.sleeps, "退避"))
	}
	want := []time.Duration{200, 400, 800, 1600, 3200, 5000, 5000, 100, 200, 400}
	for i := range want {
		want[i] *= time.Millisecond
	}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("退避序列 %v，要 %v", got, want)
		}
	}
	if _, st, ok := next(j.sub, 5*time.Second); !ok || st != recvClosed {
		t.Fatal("退避被取消要關串流")
	}
	recv(t, j.entry.done, "退避被取消要結束")
}

func seqOf(t *testing.T, raw []byte) uint64 {
	t.Helper()
	var m struct {
		Seq uint64 `json:"seq"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m.Seq
}

func TestALaggedSocketIsResentFromTheFullFrameWithoutDuplicates(t *testing.T) {
	e := snapshotOnly(t)
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	en := e.bare(k)
	e.hub.publish(en, Raw{Full: true, Cols: 80, Rows: 24, Bytes: []byte("A")})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		e.hub.Serve(r.Context(), conn, "local", "p1", 5*time.Second)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"size","cols":80,"rows":24}`)); err != nil {
		t.Fatal(err)
	}
	read := func() uint64 {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return seqOf(t, data)
	}
	if s := read(); s != 1 {
		t.Fatalf("先送回放: %d", s)
	}
	e.hub.mu.Lock()
	for range 20 {
		e.hub.publishLocked(en, Raw{Cols: 80, Rows: 24, Bytes: []byte("d")})
	}
	e.hub.mu.Unlock()
	for want := uint64(1); want <= 21; want++ {
		if s := read(); s != want {
			t.Fatalf("落後要從完整幀重送 1..21，第 %d 張是 %d", want, s)
		}
	}
	e.hub.publish(en, Raw{Full: true, Cols: 80, Rows: 24, Bytes: []byte("B")})
	if s := read(); s != 22 {
		t.Fatalf("重送過的幀不能再送一次: %d", s)
	}
}

func TestTheLastWatcherLeavingDuringTheRestartBackoffEndsTheWorkerAtOnce(t *testing.T) {
	r := newRig(t, -1)
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	j := r.hub.attach(k)
	s := recv(t, r.starts, "observe")
	s.msgs <- full()
	if nextFrame(t, j.sub, 5*time.Second) == nil {
		t.Fatal("frame")
	}
	close(s.msgs)
	recv(t, r.sleeps, "給過幀後結束要退避重開")
	j.sub.leave()
	recv(t, j.entry.done, "退避等待要吃串流的 ctx，最後一位離開就結束")
	select {
	case <-r.starts:
		t.Fatal("離開後不能再重開 observe")
	default:
	}
}

func TestTheObserveReaderGoroutineReturnsBeforeTheWorkerEnds(t *testing.T) {
	r := newRig(t, 0)
	r.hold = true
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	j := r.hub.attach(k)
	s := recv(t, r.starts, "observe")
	s.msgs <- full()
	if nextFrame(t, j.sub, 5*time.Second) == nil {
		t.Fatal("frame")
	}
	j.sub.leave()
	recv(t, s.closing, "離開要關 observe，讀取 goroutine 從 Next 醒來")
	select {
	case <-j.entry.done:
		t.Fatal("讀取 goroutine 還卡在 Next，worker 不能先結束")
	case <-time.After(300 * time.Millisecond):
	}
	close(s.release)
	recv(t, j.entry.done, "讀取 goroutine 返回後 worker 結束")
	if !s.returned.Load() {
		t.Fatal("worker 結束時讀取 goroutine 要已返回")
	}
}

func TestCancellingTheHubClosesASnapshotStreamWhoseReadIsInFlight(t *testing.T) {
	e := snapshotOnly(t)
	e.src.setScreen("p1", "x")
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	j := e.hub.attach(k)
	if nextFrame(t, j.sub, 3*time.Second) == nil {
		t.Fatal("first")
	}
	g := newGate()
	e.withGates(nil, g)
	recv(t, g.entered, "下一拍要讀")
	e.cancel()
	if err := recv(t, g.left, "Hub 取消要取消在途讀取"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, st, ok := next(j.sub, 5*time.Second); !ok || st != recvClosed {
		t.Fatalf("Hub 取消是關串流，不是送錯誤: %v %v", st, ok)
	}
	recv(t, j.entry.done, "worker 要結束")
	if e.has(k) {
		t.Fatal("登記要拿掉")
	}
}

func TestCancellingTheHubClosesAnIdleSnapshotStream(t *testing.T) {
	e := snapshotOnly(t)
	e.src.setScreen("p1", "x")
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	j := e.hub.attach(k)
	if nextFrame(t, j.sub, 3*time.Second) == nil {
		t.Fatal("first")
	}
	e.cancel()
	if _, st, ok := next(j.sub, 5*time.Second); !ok || st != recvClosed {
		t.Fatalf("Hub 取消是關串流，不是送錯誤: %v %v", st, ok)
	}
	recv(t, j.entry.done, "worker 要結束")
	if e.has(k) {
		t.Fatal("登記要拿掉")
	}
}

func TestTheLastWatcherLeavingDuringTheWakeDelayEndsTheWorkerAtOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	src := &fakeSource{program: "/bin/false", screens: map[string]string{"p1": "x"}}
	delaying := make(chan time.Duration, 8)
	h := NewHub(Options{Source: src, Background: ctx, Sleep: func(ctx context.Context, d time.Duration) bool {
		delaying <- d
		<-ctx.Done()
		return false
	}})
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	j := h.attach(k)
	if nextFrame(t, j.sub, 3*time.Second) == nil {
		t.Fatal("first")
	}
	h.Wake("local", "p1")
	if d := recv(t, delaying, "喚醒後先等一拍"); d != 50*time.Millisecond {
		t.Fatalf("喚醒後等 50ms: %v", d)
	}
	j.sub.leave()
	recv(t, j.entry.done, "喚醒等待要吃串流的 ctx，最後一位離開就結束")
}
