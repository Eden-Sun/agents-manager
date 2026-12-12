package pendingquestion

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func cacheRead(c *TailCache, key string, now time.Time, reads *atomic.Int32, value string) string {
	v, _, _ := c.ReadThrough(context.Background(), key, func() time.Time { return now }, func() (string, bool) {
		reads.Add(1)
		return value, true
	})
	return v
}

func TestConsecutiveRequestsReuseTheLastReadUntilItIsStale(t *testing.T) {
	c := &TailCache{}
	base := time.Now()
	var reads atomic.Int32
	if v := cacheRead(c, "run-a", base, &reads, "v1"); v != "v1" {
		t.Fatal(v)
	}
	if v := cacheRead(c, "run-a", base.Add(FreshFor-time.Millisecond), &reads, "v2"); v != "v1" || reads.Load() != 1 {
		t.Fatalf("fresh window must not hit the remote: %q %d", v, reads.Load())
	}
	if v := cacheRead(c, "run-b", base.Add(FreshFor-time.Millisecond), &reads, "b1"); v != "b1" || reads.Load() != 2 {
		t.Fatalf("each run has its own slot: %q %d", v, reads.Load())
	}
	if v := cacheRead(c, "run-a", base.Add(FreshFor), &reads, "v2"); v != "v2" || reads.Load() != 3 {
		t.Fatalf("stale reads again: %q %d", v, reads.Load())
	}
	if FreshFor != 4*time.Second || maxTailRuns != 256 || RemoteReadTimeout != 5*time.Second {
		t.Fatal("constants drifted from pending_question_remote.rs")
	}
}

func TestAFailedReadIsNotRetriedWithinTheFreshWindow(t *testing.T) {
	c := &TailCache{}
	base := time.Now()
	reads := 0
	for range 3 {
		v, ok, _ := c.ReadThrough(context.Background(), "run-x", func() time.Time { return base }, func() (string, bool) {
			reads++
			return "", false
		})
		if v != "" || ok {
			t.Fatal(v, ok)
		}
	}
	if reads != 1 {
		t.Fatal(reads)
	}
}

func TestConcurrentRequestsShareOneRead(t *testing.T) {
	c := &TailCache{}
	base := time.Now()
	var reads atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{})
	type res struct {
		v     string
		fresh bool
	}
	first, second := make(chan res, 1), make(chan res, 1)
	go func() {
		v, _, fresh := c.ReadThrough(context.Background(), "run-c", func() time.Time { return base }, func() (string, bool) {
			reads.Add(1)
			close(started)
			<-release
			return "tail", true
		})
		first <- res{v, fresh}
	}()
	<-started
	go func() {
		v, _, fresh := c.ReadThrough(context.Background(), "run-c", func() time.Time { return base }, func() (string, bool) {
			reads.Add(1)
			return "second", true
		})
		second <- res{v, fresh}
	}()
	time.Sleep(20 * time.Millisecond)
	close(release)
	a, b := <-first, <-second
	if a != (res{"tail", true}) || b != (res{"tail", false}) || reads.Load() != 1 {
		t.Fatalf("%v %v %d", a, b, reads.Load())
	}
}

func TestAFullCacheDropsOnlyIdleStaleSlots(t *testing.T) {
	c := &TailCache{}
	base := time.Now()
	var reads atomic.Int32
	for i := range maxTailRuns {
		cacheRead(c, "old-"+strconv.Itoa(i), base, &reads, "x")
	}
	cacheRead(c, "old-0", base.Add(FreshFor), &reads, "x")
	busy := c.slot("old-1", base)
	held := c.slot("old-2", base)
	c.release(held)
	held.mu.Lock()
	cacheRead(c, "new", base.Add(FreshFor), &reads, "y")
	held.mu.Unlock()
	c.release(busy)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.slots) != 4 || c.slots["old-0"] == nil || c.slots["old-1"] == nil || c.slots["old-2"] == nil || c.slots["new"] == nil {
		keys := []string{}
		for k := range c.slots {
			keys = append(keys, k)
		}
		t.Fatalf("kept %d: %v", len(c.slots), keys)
	}
}

func TestTheCacheKeyHoldsTheRunGenerationHostFenceAndSession(t *testing.T) {
	pane := "p"
	if got := CacheKey("r", "t", &pane, "far", "far", 7, "s"); got != "r\x00t\x00p\x00far\x00far\x007\x00s" {
		t.Fatalf("%q", got)
	}
	if got := CacheKey("r", "t", nil, "far", "far", 7, "s"); got != "r\x00t\x00\x00far\x00far\x007\x00s" {
		t.Fatalf("%q", got)
	}
}

const remoteSID = "99b1f189-867f-4f13-87d7-fb9464ef4041"

type fakeRemote struct {
	mu       sync.Mutex
	run      *db.Run
	host     string
	fence    *ports.HostFence
	current  bool
	live     string
	tail     string
	tailOK   bool
	tailErr  error
	delay    time.Duration
	sessions []string
	onRead   func(*fakeRemote)
	lives    int
}

func (f *fakeRemote) Run(context.Context, string) (*db.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.run == nil {
		return nil, nil
	}
	cp := *f.run
	return &cp, nil
}

func (f *fakeRemote) BotHost(context.Context, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.host, nil
}

func (f *fakeRemote) Fence(context.Context, string) (*ports.HostFence, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fence == nil {
		return nil, nil
	}
	cp := *f.fence
	return &cp, nil
}

func (f *fakeRemote) IsCurrent(_ context.Context, fence ports.HostFence) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.current && f.fence != nil && f.fence.SameAuthority(fence)
}

func (f *fakeRemote) LiveSession(context.Context, db.Run) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lives++
	return f.live, f.live != ""
}

func (f *fakeRemote) TailForSession(ctx context.Context, _ db.Bot, _ db.Run, _ string, session string, max int64) (string, bool, error) {
	f.mu.Lock()
	f.sessions = append(f.sessions, session+":"+strconv.FormatInt(max, 10))
	on, delay, tail, ok, err := f.onRead, f.delay, f.tail, f.tailOK, f.tailErr
	f.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return "", false, ctx.Err()
		}
	}
	if on != nil {
		on(f)
	}
	return tail, ok, err
}

func (f *fakeRemote) reads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sessions)
}

func (f *fakeRemote) set(fn func(*fakeRemote)) {
	f.mu.Lock()
	fn(f)
	f.mu.Unlock()
}

type remoteRig struct {
	f   *fakeRemote
	r   *Remote
	bot db.Bot
	run db.Run
	now time.Time
}

func newRemoteRig() *remoteRig {
	pane := "pane-b"
	run := db.Run{ID: "r", BotID: "b", State: "running", StartedAt: "t1", PaneID: &pane}
	f := &fakeRemote{run: &run, host: "far", fence: &ports.HostFence{HostID: "far", Generation: 3}, current: true, live: remoteSID,
		tail: askLine("toolu_1"), tailOK: true}
	g := &remoteRig{f: f, bot: db.Bot{ID: "b", Kind: "claude"}, run: run, now: time.Now()}
	g.r = NewRemote(f, appstate.NewBackground())
	g.r.Clock = func(string) time.Time { return g.now }
	return g
}

func (g *remoteRig) tail() (string, bool, bool) {
	return g.r.PendingTail(context.Background(), g.bot, g.run, "far")
}

func askLine(id string) string {
	return `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"` + id + `","name":"AskUserQuestion","input":{"questions":[{"question":"連線方式？"}]}}]}}`
}

func answered(id string) string {
	return askLine(id) + "\n" + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `"}]}}`
}

func TestRemoteTailIsFreshOnlyWhenItReallyRead(t *testing.T) {
	g := newRemoteRig()
	if log, ok, fresh := g.tail(); log != askLine("toolu_1") || !ok || !fresh {
		t.Fatal(log, ok, fresh)
	}
	for range 2 {
		if log, ok, fresh := g.tail(); log != askLine("toolu_1") || !ok || fresh {
			t.Fatal("cached read is not fresh", log, ok, fresh)
		}
	}
	if g.f.reads() != 1 || g.f.sessions[0] != remoteSID+":"+strconv.Itoa(TailBytes) {
		t.Fatal(g.f.sessions)
	}
	g.now = g.now.Add(FreshFor)
	if _, _, fresh := g.tail(); !fresh || g.f.reads() != 2 {
		t.Fatal("stale entry reads again", fresh, g.f.reads())
	}
}

func TestRemoteTailNeverReadsWithoutACurrentRunHostAndFence(t *testing.T) {
	other := "pane-x"
	for name, c := range map[string]struct {
		change func(g *remoteRig)
		lives  int
	}{
		"exited run":            {func(g *remoteRig) { g.run.State, g.f.run.State = "exited", "exited" }, 0},
		"stopping run":          {func(g *remoteRig) { g.run.State, g.f.run.State = "stopping", "stopping" }, 0},
		"run gone":              {func(g *remoteRig) { g.f.run = nil }, 0},
		"run of another bot":    {func(g *remoteRig) { g.f.run.BotID = "other" }, 0},
		"run state changed":     {func(g *remoteRig) { g.f.run.State = "starting" }, 0},
		"run restarted":         {func(g *remoteRig) { g.f.run.StartedAt = "t2" }, 0},
		"pane changed":          {func(g *remoteRig) { g.f.run.PaneID = &other }, 0},
		"pane cleared":          {func(g *remoteRig) { g.f.run.PaneID = nil }, 0},
		"bot moved host":        {func(g *remoteRig) { g.f.host = "elsewhere" }, 0},
		"no fence":              {func(g *remoteRig) { g.f.fence = nil }, 0},
		"fence not current":     {func(g *remoteRig) { g.f.current = false }, 1},
		"no live session":       {func(g *remoteRig) { g.f.live = "" }, 1},
		"live session is glob":  {func(g *remoteRig) { g.f.live = "99b1*" }, 1},
		"live session has path": {func(g *remoteRig) { g.f.live = "../../etc/passwd" }, 1},
	} {
		g := newRemoteRig()
		c.change(g)
		if log, ok, fresh := g.tail(); log != "" || ok || fresh || g.f.reads() != 0 || g.f.lives != c.lives {
			t.Fatalf("%s: %q %v %v reads=%d herdr=%d", name, log, ok, fresh, g.f.reads(), g.f.lives)
		}
	}
	g := newRemoteRig()
	g.run.State = "starting"
	g.f.run.State = "starting"
	if _, ok, _ := g.tail(); !ok || g.f.lives != 2 {
		t.Fatal("a starting run is current; the session is checked before and after the read", g.f.lives)
	}
}

func TestALiveSessionThatIsNotAPlainSessionIDIsNeverRead(t *testing.T) {
	for _, bad := range []string{"../../etc/passwd", "*", "99b1*", "99b1f189?", "99b1 f189", "99b1\nf189", "../", "a/b"} {
		g := newRemoteRig()
		g.f.live = bad
		if _, ok, _ := g.tail(); ok || g.f.reads() != 0 {
			t.Fatalf("%q read", bad)
		}
		if _, ok, err := g.r.RemotePendingTail(context.Background(), g.bot, g.run, "far", TailBytes); ok || err != nil || g.f.reads() != 0 {
			t.Fatalf("%q fresh read", bad)
		}
	}
}

func TestRemoteTailDiscardsAReadWhenTheSessionRunOrFenceMovesDuringIt(t *testing.T) {
	for name, move := range map[string]func(f *fakeRemote){
		"session changed": func(f *fakeRemote) { f.live = "new-session" },
		"session lost":    func(f *fakeRemote) { f.live = "" },
		"fence replaced":  func(f *fakeRemote) { f.fence = &ports.HostFence{HostID: "far", Generation: 4} },
		"host gone":       func(f *fakeRemote) { f.current = false },
		"run restarted":   func(f *fakeRemote) { f.run.StartedAt = "t2" },
	} {
		g := newRemoteRig()
		g.f.onRead = func(f *fakeRemote) { f.set(move); f.set(func(f *fakeRemote) { f.onRead = nil }) }
		if log, ok, fresh := g.tail(); log != "" || ok || fresh || g.f.reads() != 1 {
			t.Fatalf("%s: %q %v %v %d", name, log, ok, fresh, g.f.reads())
		}
	}
}

func TestANewSessionOrHostGenerationDoesNotReuseTheOldEntry(t *testing.T) {
	g := newRemoteRig()
	g.tail()
	g.f.set(func(f *fakeRemote) { f.live = "11111111-2222-3333-4444-555555555555"; f.tail = answered("toolu_1") })
	if log, _, fresh := g.tail(); log != answered("toolu_1") || !fresh || g.f.reads() != 2 {
		t.Fatal("new live session must not reuse the old session cache", fresh, g.f.reads())
	}
	g.f.set(func(f *fakeRemote) { f.fence = &ports.HostFence{HostID: "far", Generation: 9}; f.tail = "gen9" })
	if log, _, fresh := g.tail(); log != "gen9" || !fresh || g.f.reads() != 3 {
		t.Fatal("new host generation must not reuse the old cache", log, fresh)
	}
	g.f.set(func(f *fakeRemote) {
		f.fence = &ports.HostFence{HostID: "far", Generation: 9, Ticket: 77}
		f.tail = "ticket"
	})
	if log, _, fresh := g.tail(); log != "gen9" || fresh {
		t.Fatal("a new ticket of the same authority shares the entry", log, fresh)
	}
	g.run.StartedAt, g.f.run.StartedAt = "t9", "t9"
	if _, _, fresh := g.tail(); !fresh {
		t.Fatal("new run generation reads again")
	}
}

func TestAFailingOrTimedOutRemoteReadIsNullAndNotRetried(t *testing.T) {
	g := newRemoteRig()
	g.f.tailErr = errors.New("ssh: connection reset")
	for range 3 {
		if log, ok, _ := g.tail(); log != "" || ok {
			t.Fatal(log, ok)
		}
	}
	if g.f.reads() != 1 {
		t.Fatal(g.f.reads())
	}
	slow := newRemoteRig()
	slow.r.Timeout = 30 * time.Millisecond
	slow.f.delay = 5 * time.Second
	at := time.Now()
	if _, ok, fresh := slow.tail(); ok || !fresh {
		t.Fatal("timeout is a fresh null", ok, fresh)
	}
	if _, ok, fresh := slow.tail(); ok || fresh || time.Since(at) > 2*time.Second {
		t.Fatal("timeout must be cached", ok, fresh, time.Since(at))
	}
	empty := newRemoteRig()
	empty.f.tail, empty.f.tailOK = "", false
	if log, ok, _ := empty.tail(); log != "" || ok {
		t.Fatal("missing file", log, ok)
	}
}

type jevHost struct {
	*Remote
}

func (h jevHost) BotHost(ctx context.Context, botID string) (string, error) {
	return h.D.BotHost(ctx, botID)
}
func (jevHost) LocalTranscriptAllowed(context.Context, db.Bot, string) bool { return false }
func (jevHost) ReadLocalTail(context.Context, string, int64) (string, bool) { return "", false }

func TestTheCheckAfterJevAlwaysReadsTheRemoteFreshWhileTheTailIsCached(t *testing.T) {
	g := newRemoteRig()
	ctx := context.Background()
	h := jevHost{g.r}
	if _, ok, fresh := g.tail(); !ok || !fresh || g.f.reads() != 1 {
		t.Fatal(ok, fresh)
	}
	for i := range 2 {
		if !QuestionPending(ctx, appstate.NewBackground(), h, g.bot, g.run, "toolu_1") || g.f.reads() != i+2 {
			t.Fatal("before and after asking Jev each read the remote", g.f.reads())
		}
	}
	g.f.set(func(f *fakeRemote) { f.tail = answered("toolu_1") })
	if log, _, fresh := g.tail(); log != askLine("toolu_1") || fresh {
		t.Fatal("the tail is still cached", fresh)
	}
	if QuestionPending(ctx, appstate.NewBackground(), h, g.bot, g.run, "toolu_1") || g.f.reads() != 4 {
		t.Fatal("a question answered while Jev was thinking must not stay pending", g.f.reads())
	}
	g.f.set(func(f *fakeRemote) { f.live = "" })
	if QuestionPending(ctx, appstate.NewBackground(), h, g.bot, g.run, "toolu_1") || g.f.reads() != 4 {
		t.Fatal("no live session, no read")
	}
}

func TestTheRemoteTailRulesAreRusts(t *testing.T) {
	src, err := os.ReadFile("../../../daemon/src/runners/pending_question_remote.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{
		"pub const REMOTE_READ_TIMEOUT: Duration = Duration::from_secs(5);",
		"pub const FRESH_FOR: Duration = Duration::from_secs(4);",
		"const MAX_RUNS: usize = 256;",
		`format!("{run_id}\0{started_at}\0{}\0{host}\0{host_id}\0{host_generation}\0{session}", pane.unwrap_or(""))`,
		`if !matches!(run.state.as_str(), "starting" | "running") {`,
		"|| current.pane_id != run.pane_id",
		"if live.as_deref() != Some(session.as_str()) {",
	} {
		if !strings.Contains(string(src), f) {
			t.Fatalf("pending_question_remote.rs no longer has %q", f)
		}
	}
}
