package promptcache

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func offsetOf(p *uint64) int64 {
	if p == nil {
		return -1
	}
	return int64(*p)
}

func remoteChunk(text string, next uint64) (ports.RemoteRollout, bool) {
	return ports.RemoteRollout{Text: text, Next: next}, true
}

func newStore() (*Store, *portstest.FakeClock) {
	clock := portstest.NewFakeClock(0)
	return New(clock), clock
}

func (s *Store) readingState(runID string) (uint64, int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[runID]
	if e == nil {
		return 0, 0, false
	}
	ctx := int64(-1)
	if e.usage != nil {
		ctx = e.usage.Input
	}
	return e.offset, ctx, true
}

type goSpawner struct{ wg sync.WaitGroup }

func (g *goSpawner) Go(ctx context.Context, _ string, fn func(context.Context)) {
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		fn(ctx)
	}()
}

func TestCodexContextPctIsTheLastRequestOverTheWindow(t *testing.T) {
	s, _ := newStore()
	run := "r-codex-ctx-pct"
	if _, ok := s.CodexContextPct(run); ok {
		t.Fatal("還沒讀到 rollout")
	}
	u, _, _ := LastTokenCountWithTotal(rollout)
	s.entries[run] = &entry{usage: &u}
	pct, ok := s.CodexContextPct(run)
	if !ok || pct-17667.0/258400.0*100 > 1e-9 || pct-17667.0/258400.0*100 < -1e-9 {
		t.Fatalf("pct = %v,%v", pct, ok)
	}
	zero := u
	zero.Window = 0
	s.entries[run] = &entry{usage: &zero}
	if _, ok := s.CodexContextPct(run); ok {
		t.Fatal("視窗大小不明不猜")
	}
}

func TestRetainRunsForgetsFinishedRuns(t *testing.T) {
	s, _ := newStore()
	s.entries["r-retain-pc"] = &entry{}
	s.entries["other"] = &entry{}
	s.RetainRuns([]string{"other"})
	if _, ok := s.entries["r-retain-pc"]; ok {
		t.Fatal("結束的 run 不留記錄")
	}
	if _, ok := s.entries["other"]; !ok {
		t.Fatal("仍在跑的 run 要留")
	}
}

func TestRecordSessionTotalUpdatesEveryRunOfThatSession(t *testing.T) {
	s, _ := newStore()
	s.entries["a"] = &entry{sessionID: "s1"}
	s.entries["b"] = &entry{sessionID: "s1"}
	s.entries["c"] = &entry{sessionID: "s2"}
	s.RecordSessionTotal("s1", CodexTotalUsage{Input: 9, Cached: 4, Output: 2})
	if s.entries["a"].total == nil || *s.entries["b"].total != (CodexTotalUsage{Input: 9, Cached: 4, Output: 2}) {
		t.Fatal("同 session 的 run 要更新")
	}
	if s.entries["c"].total != nil {
		t.Fatal("別的 session 不動")
	}
}

func TestRemoteCodexReadsOnATimerAndResumesFromTheOffset(t *testing.T) {
	s, clock := newStore()
	run := "r-remote-timer"
	lines := strings.Split(rollout, "\n")
	two := lines[2] + "\n"
	three := lines[3] + "\n"
	ctx := context.Background()
	var calls []int64
	record := func(off *uint64) { calls = append(calls, offsetOf(off)) }

	changed, _ := s.RefreshRemote(ctx, run, "s1", func(_ context.Context, off *uint64, _ uint64) (ports.RemoteRollout, bool) {
		record(off)
		return remoteChunk(two, uint64(len(two)))
	})
	if !changed {
		t.Fatal("第一次讀到讀數要算變動")
	}
	if off, ctxTok, _ := s.readingState(run); off != uint64(len(two)) || ctxTok != 13547 {
		t.Fatalf("state = %d %d", off, ctxTok)
	}

	changed, _ = s.RefreshRemote(ctx, run, "s1", func(_ context.Context, off *uint64, _ uint64) (ports.RemoteRollout, bool) {
		record(off)
		return remoteChunk("", 0)
	})
	if changed || len(calls) != 1 {
		t.Fatalf("節流間隔內不讀：changed=%v calls=%d", changed, len(calls))
	}

	clock.Advance(RemoteEvery)
	n := uint64(len(two))
	changed, _ = s.RefreshRemote(ctx, run, "s1", func(_ context.Context, off *uint64, _ uint64) (ports.RemoteRollout, bool) {
		record(off)
		return remoteChunk("", n)
	})
	if changed || calls[1] != int64(n) {
		t.Fatalf("只從上次位移起讀：changed=%v calls=%v", changed, calls)
	}
	if off, ctxTok, _ := s.readingState(run); off != n || ctxTok != 13547 {
		t.Fatalf("state = %d %d", off, ctxTok)
	}

	clock.Advance(RemoteEvery)
	s.RefreshRemote(ctx, run, "s1", func(_ context.Context, off *uint64, _ uint64) (ports.RemoteRollout, bool) {
		record(off)
		return ports.RemoteRollout{}, false
	})
	if off, ctxTok, _ := s.readingState(run); off != n || ctxTok != 13547 {
		t.Fatalf("失敗保留讀數：%d %d", off, ctxTok)
	}
	s.RefreshRemote(ctx, run, "s1", func(_ context.Context, off *uint64, _ uint64) (ports.RemoteRollout, bool) {
		record(off)
		return ports.RemoteRollout{}, false
	})
	if len(calls) != 3 {
		t.Fatalf("失敗後退避中不再讀：calls=%d", len(calls))
	}

	clock.Advance(RemoteEvery)
	total := n + uint64(len(three))
	changed, _ = s.RefreshRemote(ctx, run, "s1", func(_ context.Context, off *uint64, _ uint64) (ports.RemoteRollout, bool) {
		record(off)
		return remoteChunk(three, total)
	})
	if !changed {
		t.Fatal("新讀數要算變動")
	}
	if off, ctxTok, _ := s.readingState(run); off != total || ctxTok != 17667 {
		t.Fatalf("state = %d %d", off, ctxTok)
	}

	changed, _ = s.RefreshRemote(ctx, "r-remote-timer", "s2", func(_ context.Context, off *uint64, _ uint64) (ports.RemoteRollout, bool) {
		record(off)
		return remoteChunk("", 0)
	})
	if changed || calls[len(calls)-1] != -1 {
		t.Fatalf("新 session 從頭讀：calls=%v", calls)
	}
}

func TestRemoteCodexFollowsTheOffsetTheReaderReturnsAfterARotation(t *testing.T) {
	s, clock := newStore()
	run := "r-remote-rotate"
	lines := strings.Split(rollout, "\n")
	big := lines[2] + "\n" + lines[3] + "\n"
	ctx := context.Background()
	s.RefreshRemote(ctx, run, "s1", func(_ context.Context, _ *uint64, _ uint64) (ports.RemoteRollout, bool) {
		return remoteChunk(big, uint64(len(big)))
	})
	clock.Advance(RemoteEvery)
	short := lines[2] + "\n"
	s.RefreshRemote(ctx, run, "s1", func(_ context.Context, _ *uint64, _ uint64) (ports.RemoteRollout, bool) {
		return remoteChunk(short, uint64(len(short)))
	})
	if off, ctxTok, _ := s.readingState(run); off != uint64(len(short)) || ctxTok != 13547 {
		t.Fatalf("rotation state = %d %d", off, ctxTok)
	}
}

func TestASlowRemoteReadNeverHoldsThePatrolAndIsNeverDoubled(t *testing.T) {
	s, _ := newStore()
	sp := &goSpawner{}
	run := "r-remote-inflight"
	gate := make(chan struct{})
	started := time.Now()
	if !s.SpawnRemoteOnce(context.Background(), sp, run, func(context.Context) { <-gate }) {
		t.Fatal("第一次應該起")
	}
	if time.Since(started) > 100*time.Millisecond {
		t.Fatal("巡邏不等遠端讀取")
	}
	if s.SpawnRemoteOnce(context.Background(), sp, run, func(context.Context) {}) {
		t.Fatal("同一 run 還在飛就不另起")
	}
	close(gate)
	sp.wg.Wait()
	if !s.SpawnRemoteOnce(context.Background(), sp, run, func(context.Context) {}) {
		t.Fatal("在飛標記沒有清掉")
	}
	sp.wg.Wait()
}

func TestTheFirstRemoteReadIsTheContextCapAndAMissingTokenCountLooksBackOnce(t *testing.T) {
	s, clock := newStore()
	run := "r-remote-wide"
	lines := strings.Split(rollout, "\n")
	two := lines[2] + "\n"
	filler := "x\n"
	type call struct {
		off int64
		cap uint64
	}
	var calls []call
	read := func(_ context.Context, off *uint64, capBytes uint64) (ports.RemoteRollout, bool) {
		calls = append(calls, call{offsetOf(off), capBytes})
		if capBytes == TailBytes {
			return remoteChunk(filler, uint64(len(filler)))
		}
		return remoteChunk(two, uint64(len(two)))
	}
	ctx := context.Background()
	if changed, _ := s.RefreshRemote(ctx, run, "s1", read); !changed {
		t.Fatal("往前補到的讀數算變動")
	}
	want := []call{{-1, TailBytes}, {-1, RemoteBackwardBytes}}
	if len(calls) != 2 || calls[0] != want[0] || calls[1] != want[1] {
		t.Fatalf("calls = %+v", calls)
	}
	if off, ctxTok, _ := s.readingState(run); off != uint64(len(two)) || ctxTok != 13547 {
		t.Fatalf("state = %d %d", off, ctxTok)
	}
	clock.Advance(RemoteEvery)
	s.RefreshRemote(ctx, run, "s1", func(_ context.Context, off *uint64, capBytes uint64) (ports.RemoteRollout, bool) {
		calls = append(calls, call{offsetOf(off), capBytes})
		return remoteChunk(filler, uint64(len(two)+len(filler)))
	})
	if len(calls) != 3 {
		t.Fatalf("只往前補一次：calls=%+v", calls)
	}
	if calls[2] != (call{int64(len(two)), TailBytes}) {
		t.Fatalf("之後只讀新增：%+v", calls[2])
	}
}

func TestATimedOutRemoteReadNeverEscalatesToTheWideRead(t *testing.T) {
	s, clock := newStore()
	run := "r-remote-timeout"
	ctx := context.Background()
	var calls []uint64
	for i := 0; i < 3; i++ {
		s.RefreshRemote(ctx, run, "s1", func(_ context.Context, _ *uint64, capBytes uint64) (ports.RemoteRollout, bool) {
			calls = append(calls, capBytes)
			return ports.RemoteRollout{}, false
		})
		clock.Advance(RemoteEvery)
	}
	if len(calls) != 3 {
		t.Fatalf("calls = %v", calls)
	}
	for _, c := range calls {
		if c != TailBytes {
			t.Fatalf("逾時不升級到寬讀：%v", calls)
		}
	}
}

func TestALocalCodexRunReadsItsOwnRolloutAndTheTotalsSyncOnce(t *testing.T) {
	s, _ := newStore()
	ctx := context.Background()
	path := t.TempDir() + "/rollout-local-sess.jsonl"
	writeFile(t, path, rollout)
	missing := func(context.Context) (string, bool) { return "", false }
	found := func(context.Context) (string, bool) { return path, true }

	if changed, totals := s.RefreshLocal(ctx, localfs.New(), "run-sync-1", "sess-child", missing); changed || totals != nil {
		t.Fatalf("還沒有 rollout：%v %v", changed, totals)
	}
	changed, totals := s.RefreshLocal(ctx, localfs.New(), "run-sync-1", "sess-child", found)
	if !changed || totals == nil {
		t.Fatalf("讀到 rollout 要變動並同步 total：%v %v", changed, totals)
	}
	if totals.Total != (CodexTotalUsage{Input: 31214, Cached: 24064, Output: 552}) || totals.Context == nil || *totals.Context != 17667 {
		t.Fatalf("totals = %+v ctx=%v", totals.Total, totals.Context)
	}
	if off, ctxTok, _ := s.readingState("run-sync-1"); off != uint64(len(rollout)) || ctxTok != 17667 {
		t.Fatalf("state = %d %d", off, ctxTok)
	}
	changed, totals = s.RefreshLocal(ctx, localfs.New(), "run-sync-1", "sess-child", missing)
	if changed || totals != nil {
		t.Fatalf("沒有新行、不重複同步：%v %v", changed, totals)
	}
}

func TestACompactionReadingLeavesNoWarmCacheAndNoContextSize(t *testing.T) {
	ttl := int64(3600)
	got := FromCodexUsage(CodexUsage{Input: 0, Window: 400_000, AtMs: 1_000_000}, &ttl, 1_001_000)
	if got["warm"] != false || got["context_used_tokens"] != nil || got["context_used_pct"] != nil || got["recache_tokens_if_cold"] != nil || got["context_size"] != int64(400_000) {
		t.Fatal(got)
	}
	got = FromCodexUsage(CodexUsage{Input: 30_000, Window: 400_000, AtMs: 1_000_000}, &ttl, 1_001_000)
	if got["warm"] != true || got["context_used_tokens"] != int64(30_000) || got["recache_tokens_if_cold"] != int64(30_000) {
		t.Fatal(got)
	}
}
