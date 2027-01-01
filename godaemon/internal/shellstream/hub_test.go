package shellstream

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeSource struct {
	mu       sync.Mutex
	program  string
	screens  map[string]string
	reads    int
	geoms    int
	observes int
	geomErr  error
	lines    []uint32
	geomGate *gate
	readGate *gate
}

type gate struct {
	pass    chan struct{}
	entered chan struct{}
	left    chan error
}

func newGate() *gate {
	return &gate{pass: make(chan struct{}), entered: make(chan struct{}, 64), left: make(chan error, 64)}
}

func (g *gate) wait(ctx context.Context) error {
	if g == nil {
		return nil
	}
	g.entered <- struct{}{}
	select {
	case <-g.pass:
		g.left <- nil
		return nil
	case <-ctx.Done():
		g.left <- ctx.Err()
		return ctx.Err()
	}
}

func (f *fakeSource) gates() (*gate, *gate) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.geomGate, f.readGate
}

func (f *fakeSource) setScreen(pane, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.screens[pane] = text
}

func (f *fakeSource) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads, f.geoms
}

func (f *fakeSource) ObserveCmd(_ context.Context, _, pane string, cols, rows uint32) (herdr.ObserveCmd, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.observes++
	if _, ok := f.screens[pane]; !ok {
		return herdr.ObserveCmd{}, &ports.LcError{Kind: ports.LcNotFound, Message: "shell"}
	}
	return herdr.LocalObserveCmd(f.program, "/nonexistent/herdr.sock", pane, cols, rows), nil
}

func (f *fakeSource) ReadQuick(ctx context.Context, _, pane string, lines uint32) (string, error) {
	if _, g := f.gates(); g != nil {
		if err := g.wait(ctx); err != nil {
			return "", err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	f.lines = append(f.lines, lines)
	s, ok := f.screens[pane]
	if !ok {
		return "", &ports.LcError{Kind: ports.LcNotFound, Message: "shell"}
	}
	if s == "__READ_ERROR__" {
		return "", &ports.LcError{Kind: ports.LcUpstream, Message: "herdr socket /run/secret"}
	}
	return s, nil
}

func (f *fakeSource) GeometryChecked(ctx context.Context, _, pane string) (*uint32, *uint32, error) {
	if g, _ := f.gates(); g != nil {
		if err := g.wait(ctx); err != nil {
			return nil, nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.geoms++
	if f.geomErr != nil {
		return nil, nil, f.geomErr
	}
	if _, ok := f.screens[pane]; !ok {
		return nil, nil, &ports.LcError{Kind: ports.LcNotFound, Message: "shell"}
	}
	return u32(80), u32(24), nil
}

const helloThenHang = `printf '{"type":"terminal.frame","seq":1,"encoding":"ansi","width":%s,"height":%s,"full":true,"bytes":"aGVsbG8="}\n' "$6" "$8"; exec sleep 30`

func fakeObserve(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "observe.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

type env struct {
	hub    *Hub
	src    *fakeSource
	cancel context.CancelFunc
}

func newEnv(t *testing.T, program string) env {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	src := &fakeSource{program: program, screens: map[string]string{}}
	return env{hub: NewHub(Options{Source: src, Background: ctx}), src: src, cancel: cancel}
}

func snapshotOnly(t *testing.T) env { return newEnv(t, "/bin/false") }

func (e env) watch(t *testing.T, pane string, cols, rows uint32) (Key, *sub) {
	t.Helper()
	k := Key{Host: "local", PaneID: pane, Cols: cols, Rows: rows}
	j := e.hub.attach(k)
	t.Cleanup(func() { j.sub.leave(); e.hub.Wake("local", pane) })
	return k, j.sub
}

func next(s *sub, within time.Duration) (event, recvStatus, bool) {
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	for {
		if ev, st, ok := s.poll(); ok {
			return ev, st, true
		}
		select {
		case <-s.signal:
		case <-deadline.C:
			return event{}, 0, false
		}
	}
}

func nextFrame(t *testing.T, s *sub, within time.Duration) *Frame {
	t.Helper()
	ev, st, ok := next(s, within)
	if !ok || st != recvEvent || ev.frame == nil {
		return nil
	}
	return ev.frame
}

func joinedFrame(t *testing.T, j joined, within time.Duration) *Frame {
	t.Helper()
	if len(j.replay) > 0 {
		return j.replay[0]
	}
	return nextFrame(t, j.sub, within)
}

func snapText(f *Frame) string {
	if s, ok := f.Body.(Snapshot); ok {
		return s.Text
	}
	return fmt.Sprintf("<not a snapshot: %#v>", f.Body)
}

func (e env) bare(k Key) *entry {
	e.hub.mu.Lock()
	defer e.hub.mu.Unlock()
	en := e.hub.newEntry(k)
	e.hub.entries[k] = en
	return en
}

func (e env) has(k Key) bool {
	e.hub.mu.Lock()
	defer e.hub.mu.Unlock()
	_, ok := e.hub.entries[k]
	return ok
}

func TestAStillScreenIsNotPushedAndAChangedOneIsPushedOnce(t *testing.T) {
	e := snapshotOnly(t)
	e.src.setScreen("p1", "hello")
	_, s := e.watch(t, "p1", 80, 24)
	first := nextFrame(t, s, 2*time.Second)
	if first == nil || first.Seq != 1 || snapText(first) != "hello" {
		t.Fatalf("連上先來一張完整畫面: %#v", first)
	}
	time.Sleep(400 * time.Millisecond)
	if _, _, ok := s.poll(); ok {
		t.Fatal("畫面沒變就不推")
	}
	e.src.setScreen("p1", "hello\nworld")
	second := nextFrame(t, s, 2*time.Second)
	if second == nil || second.Seq != 2 || snapText(second) != "hello\nworld" {
		t.Fatalf("變了要推: %#v", second)
	}
}

func TestTheLoopStopsAndForgetsThePaneWhenTheLastWatcherLeaves(t *testing.T) {
	e := newEnv(t, fakeObserve(t, helloThenHang))
	e.src.setScreen("p1", "x")
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	j := e.hub.attach(k)
	if !e.has(k) {
		t.Fatal("登記要在")
	}
	j.sub.leave()
	e.hub.Wake("local", "p1")
	deadline := time.Now().Add(2 * time.Second)
	for e.has(k) {
		if time.Now().After(deadline) {
			t.Fatal("最後一個觀看者離開後，迴圈與登記都要收掉")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestWatchersOfOnePaneAndSizeShareOneLoop(t *testing.T) {
	e := snapshotOnly(t)
	e.src.setScreen("p1", "shared")
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	a := e.hub.attach(k)
	b := e.hub.attach(k)
	if !a.spawn || b.spawn {
		t.Fatalf("第一個觀看者開迴圈、第二個只加入: %v %v", a.spawn, b.spawn)
	}
	e.hub.mu.Lock()
	n := len(e.hub.entries[k].subs)
	e.hub.mu.Unlock()
	if n != 2 {
		t.Fatalf("receivers=%d", n)
	}
	a.sub.leave()
	b.sub.leave()
	e.hub.Wake("local", "p1")
}

func TestAWakeAfterASendPushesTheChangeWithoutWaitingForTheIdleInterval(t *testing.T) {
	e := snapshotOnly(t)
	e.src.setScreen("p1", "$ ")
	_, s := e.watch(t, "p1", 80, 24)
	if nextFrame(t, s, 2*time.Second) == nil {
		t.Fatal("first")
	}
	time.Sleep(1600 * time.Millisecond)
	e.src.setScreen("p1", "$ ls")
	e.hub.Wake("local", "p1")
	f := nextFrame(t, s, 400*time.Millisecond)
	if f == nil || snapText(f) != "$ ls" {
		t.Fatalf("喚醒後應在閒置間隔（最多 1s）之前推出來: %#v", f)
	}
}

func TestAPaneThatIsGoneEndsTheStreamWithAnErrorCode(t *testing.T) {
	e := snapshotOnly(t)
	e.src.setScreen("p1", "__READ_ERROR__")
	k, s := e.watch(t, "p1", 80, 24)
	ev, st, ok := next(s, 2*time.Second)
	if !ok || st != recvEvent || ev.code != "upstream" {
		t.Fatalf("讀取失敗要回錯誤碼: %#v %v %v", ev, st, ok)
	}
	if _, st, ok := next(s, time.Second); !ok || st != recvClosed {
		t.Fatalf("錯誤之後串流關閉: %v %v", st, ok)
	}
	if e.has(k) {
		t.Fatal("登記要拿掉")
	}
}

func TestAnIdlePaneCostsOneReadPerTickNotTheFullCheck(t *testing.T) {
	e := snapshotOnly(t)
	e.src.setScreen("p1", "idle")
	_, s := e.watch(t, "p1", 80, 24)
	if nextFrame(t, s, 2*time.Second) == nil {
		t.Fatal("first")
	}
	reads0, gets0 := e.src.counts()
	time.Sleep(500 * time.Millisecond)
	reads1, gets1 := e.src.counts()
	if reads := reads1 - reads0; reads < 2 {
		t.Fatalf("閒置時照常每拍讀：reads=%d", reads)
	}
	if gets := gets1 - gets0; gets > 1 {
		t.Fatalf("閒置時不該每拍都查身分：geometry=%d", gets)
	}
}

func TestTheGeometryIsRecheckedOnceASecondWhileIdle(t *testing.T) {
	e := snapshotOnly(t)
	e.src.setScreen("p1", "idle")
	_, s := e.watch(t, "p1", 80, 24)
	if nextFrame(t, s, 2*time.Second) == nil {
		t.Fatal("first")
	}
	_, gets0 := e.src.counts()
	time.Sleep(2300 * time.Millisecond)
	_, gets1 := e.src.counts()
	if gets := gets1 - gets0; gets < 1 || gets > 3 {
		t.Fatalf("閒置時每秒左右確認一次身分：geometry=%d", gets)
	}
}

func TestObserveFramesAreForwardedAsTheyAre(t *testing.T) {
	e := newEnv(t, fakeObserve(t, helloThenHang))
	e.src.setScreen("p1", "unused")
	_, s := e.watch(t, "p1", 100, 30)
	f := nextFrame(t, s, 3*time.Second)
	if f == nil {
		t.Fatal("observe 的完整幀要推出來")
	}
	r, ok := f.Body.(Raw)
	if f.Seq != 1 || !ok || !r.Full || r.Cols != 100 || r.Rows != 30 || string(r.Bytes) != "hello" {
		t.Fatalf("%#v", f)
	}
	if got := string(f.Message()); got != `{"cols":100,"data":"aGVsbG8=","full":true,"rows":30,"seq":1,"type":"raw"}` {
		t.Fatal(got)
	}
	if reads, _ := e.src.counts(); reads != 0 {
		t.Fatalf("observe 可用時不輪詢 pane.read: %d", reads)
	}
}

func TestADifferentSizeGetsItsOwnObserveStream(t *testing.T) {
	e := newEnv(t, fakeObserve(t, helloThenHang))
	e.src.setScreen("p1", "unused")
	_, a := e.watch(t, "p1", 80, 24)
	_, b := e.watch(t, "p1", 100, 30)
	fa, fb := nextFrame(t, a, 3*time.Second), nextFrame(t, b, 3*time.Second)
	if fa == nil || fb == nil {
		t.Fatal("兩個尺寸都要有幀")
	}
	if r := fa.Body.(Raw); r.Cols != 80 || r.Rows != 24 {
		t.Fatalf("%#v", r)
	}
	if r := fb.Body.(Raw); r.Cols != 100 || r.Rows != 30 {
		t.Fatalf("%#v", r)
	}
}

func TestAnObserveThatExitsIsRestartedAndItsNewFirstFrameIsFull(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	body := fmt.Sprintf(`F='%s'; n=$(cat "$F" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$F"
if [ $n -eq 1 ]; then B=aGVsbG8=; else B=d29ybGQ=; fi
printf '{"type":"terminal.frame","seq":%%s,"encoding":"ansi","width":80,"height":24,"full":true,"bytes":"%%s"}\n' $n $B
if [ $n -eq 1 ]; then exit 0; fi
exec sleep 30`, count)
	e := newEnv(t, fakeObserve(t, body))
	e.src.setScreen("p1", "unused")
	_, s := e.watch(t, "p1", 80, 24)
	first := nextFrame(t, s, 3*time.Second)
	if first == nil || string(first.Body.(Raw).Bytes) != "hello" || !first.Body.(Raw).Full {
		t.Fatalf("第一趟: %#v", first)
	}
	second := nextFrame(t, s, 3*time.Second)
	if second == nil || string(second.Body.(Raw).Bytes) != "world" || !second.Body.(Raw).Full {
		t.Fatalf("斷線後重開: %#v", second)
	}
	if second.Seq <= first.Seq {
		t.Fatal("seq 接著算")
	}
	if e.hub.cooling("local") {
		t.Fatal("給過幀的 observe 結束是重開，不是退回快照")
	}
}

func TestAnObserveThatCannotStartFallsBackToSnapshotFrames(t *testing.T) {
	e := snapshotOnly(t)
	e.src.setScreen("p1", "fallback")
	_, s := e.watch(t, "p1", 80, 24)
	f := nextFrame(t, s, 3*time.Second)
	if f == nil || snapText(f) != "fallback" {
		t.Fatalf("快照要照樣來: %#v", f)
	}
	if string(f.Message())[:1] != "{" || f.Body.(Snapshot).Cols == nil {
		t.Fatal(string(f.Message()))
	}
	if !e.hub.cooling("local") {
		t.Fatal("起不來要冷卻，之後不要每次都重試")
	}
	e.src.mu.Lock()
	observes := e.src.observes
	e.src.mu.Unlock()
	_, s2 := e.watch(t, "p1", 100, 30)
	if nextFrame(t, s2, 3*time.Second) == nil {
		t.Fatal("冷卻期間的新串流直接走快照")
	}
	e.src.mu.Lock()
	defer e.src.mu.Unlock()
	if e.src.observes != observes {
		t.Fatalf("冷卻期間不再試 observe: %d → %d", observes, e.src.observes)
	}
}

func TestAProgramThatCannotBeExecutedFallsBackToo(t *testing.T) {
	e := newEnv(t, filepath.Join(t.TempDir(), "missing"))
	e.src.setScreen("p1", "fallback")
	_, s := e.watch(t, "p1", 80, 24)
	if f := nextFrame(t, s, 3*time.Second); f == nil || snapText(f) != "fallback" {
		t.Fatalf("%#v", f)
	}
	if !e.hub.cooling("local") {
		t.Fatal("cooling")
	}
}

func TestACooldownDoesNotOutliveItsHubOrSixtySeconds(t *testing.T) {
	old := snapshotOnly(t)
	old.hub.startCooldown("local")
	if !old.hub.cooling("local") || old.hub.cooling("m4p") {
		t.Fatal("冷卻只算設下它的 host")
	}
	if snapshotOnly(t).hub.cooling("local") {
		t.Fatal("新的 Hub 不繼承舊的冷卻")
	}
	base := time.Unix(1_000_000, 0)
	clock := base
	h := NewHub(Options{Source: &fakeSource{}, Now: func() time.Time { return clock }})
	h.startCooldown("local")
	clock = base.Add(60*time.Second - time.Nanosecond)
	if !h.cooling("local") {
		t.Fatal("60 秒內還在冷卻")
	}
	clock = base.Add(60 * time.Second)
	if h.cooling("local") {
		t.Fatal("滿 60 秒就再試 observe")
	}
	if len(h.cooldowns) != 0 {
		t.Fatal("過期的登記要清掉")
	}
}

func TestAGeometryFailureDuringObserveEndsTheStream(t *testing.T) {
	e := newEnv(t, fakeObserve(t, helloThenHang))
	e.src.setScreen("p1", "unused")
	k, s := e.watch(t, "p1", 80, 24)
	if nextFrame(t, s, 3*time.Second) == nil {
		t.Fatal("first")
	}
	e.src.mu.Lock()
	e.src.geomErr = &ports.LcError{Kind: ports.LcNotFound, Message: "shell"}
	e.src.mu.Unlock()
	ev, st, ok := next(s, 3*time.Second)
	if !ok || st != recvEvent || ev.code != "not_found" {
		t.Fatalf("observe 期間每秒確認身分，pane 換了就結束: %#v %v %v", ev, st, ok)
	}
	if e.has(k) {
		t.Fatal("登記要拿掉")
	}
}

func TestAnObserveClientFailureEndsTheStreamWithItsCode(t *testing.T) {
	e := newEnv(t, fakeObserve(t, helloThenHang))
	_, s := e.watch(t, "gone", 80, 24)
	ev, st, ok := next(s, 2*time.Second)
	if !ok || st != recvEvent || ev.code != "not_found" {
		t.Fatalf("%#v %v %v", ev, st, ok)
	}
	if e.hub.cooling("local") {
		t.Fatal("pane 不在不是 observe 不可用，不冷卻")
	}
}

func TestALateWatcherGetsTheFullFrameBeforeTheLaterDeltas(t *testing.T) {
	e := snapshotOnly(t)
	k := Key{Host: "local", PaneID: "w-replay", Cols: 80, Rows: 24}
	en := e.bare(k)
	e.hub.publish(en, Raw{Full: true, Cols: 80, Rows: 24, Bytes: []byte("A")})
	e.hub.publish(en, Raw{Cols: 80, Rows: 24, Bytes: []byte("B")})
	j := e.hub.join(k)
	if j.spawn {
		t.Fatal("spawn")
	}
	var got []string
	for _, f := range j.replay {
		got = append(got, string(f.Body.(Raw).Bytes))
	}
	if fmt.Sprint(got) != "[A B]" {
		t.Fatalf("完整幀在前，差異接在後: %v", got)
	}
	e.hub.publish(en, Raw{Full: true, Cols: 80, Rows: 24, Bytes: []byte("C")})
	if r := e.hub.replayOf(en); len(r) != 1 || r[0].Seq != 3 {
		t.Fatalf("新的完整幀清掉舊回放: %#v", r)
	}
}

func TestADeltaBeforeAnyFullFrameIsDropped(t *testing.T) {
	e := snapshotOnly(t)
	k := Key{Host: "local", PaneID: "w-delta", Cols: 80, Rows: 24}
	en := e.bare(k)
	if e.hub.publish(en, Raw{Cols: 80, Rows: 24, Bytes: []byte("orphan")}) {
		t.Fatal("over")
	}
	if len(e.hub.replayOf(en)) != 0 {
		t.Fatal("沒有基準的差異要丟掉")
	}
	e.hub.publish(en, Raw{Full: true, Cols: 80, Rows: 24, Bytes: []byte("A")})
	if r := e.hub.replayOf(en); len(r) != 1 || r[0].Seq != 1 {
		t.Fatalf("丟掉的差異不佔 seq: %#v", r)
	}
}

func TestTheReplayOverflowAsksForARestart(t *testing.T) {
	e := snapshotOnly(t)
	k := Key{Host: "local", PaneID: "w-over", Cols: 80, Rows: 24}
	en := e.bare(k)
	if e.hub.publish(en, Raw{Full: true, Bytes: make([]byte, 256*1024)}) {
		t.Fatal("剛好上限不算超過")
	}
	if !e.hub.publish(en, Raw{Bytes: []byte("x")}) {
		t.Fatal("位元組超過上限要重開")
	}
	e.hub.publish(en, Raw{Full: true})
	for i := 1; i < 1024; i++ {
		if e.hub.publish(en, Raw{}) {
			t.Fatalf("第 %d 幀還沒超過", i+1)
		}
	}
	if !e.hub.publish(en, Raw{}) {
		t.Fatal("幀數超過上限要重開")
	}
}

func TestASlowWatcherIsToldItLaggedAndKeepsTheNewestFrames(t *testing.T) {
	e := snapshotOnly(t)
	k := Key{Host: "local", PaneID: "w-lag", Cols: 80, Rows: 24}
	en := e.bare(k)
	j := e.hub.join(k)
	e.hub.publish(en, Raw{Full: true})
	for range 16 + 3 {
		e.hub.publish(en, Raw{})
	}
	if _, st, ok := j.sub.poll(); !ok || st != recvLagged {
		t.Fatalf("先告知掉幀: %v %v", st, ok)
	}
	ev, st, ok := j.sub.poll()
	if !ok || st != recvEvent || ev.frame.Seq != 5 {
		t.Fatalf("接著從仍在緩衝裡最舊的一幀繼續: %#v", ev)
	}
}
