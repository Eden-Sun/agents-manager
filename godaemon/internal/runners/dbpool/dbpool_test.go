package dbpool

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func logger() (*slog.Logger, *syncBuf) {
	var buf syncBuf
	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}

func onePool(t *testing.T) *sql.DB {
	t.Helper()
	dir, ro := testdb.Fresh(t, "")
	ro.Close()
	pool, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { pool.Close() })
	return pool
}

type steps struct {
	waits chan time.Duration
	goOn  chan bool
}

func newSteps() *steps { return &steps{waits: make(chan time.Duration), goOn: make(chan bool)} }

func (s *steps) wait(ctx context.Context, d time.Duration) bool {
	select {
	case s.waits <- d:
	case <-ctx.Done():
		return false
	}
	select {
	case ok := <-s.goOn:
		return ok
	case <-ctx.Done():
		return false
	}
}

func TestAcquisitionProbeDetectsExhaustionAndRecovery(t *testing.T) {
	t.Parallel()
	pool := onePool(t)
	log, buf := logger()
	held, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if Probe(context.Background(), pool, log, 10*time.Millisecond) {
		t.Fatal("exhausted pool must fail the probe")
	}
	out := buf.String()
	for _, want := range []string{"consumer=sqlite_pool_health", "max=1", "size=1", "idle=0", "waited_ms=", ErrPoolTimedOut.Error()} {
		if !strings.Contains(out, want) {
			t.Fatalf("log lacks %q: %s", want, out)
		}
	}
	held.Close()
	if !Probe(context.Background(), pool, log, 2*time.Second) {
		t.Fatal("pool recovered: probe must pass")
	}
}

func TestPoolHealthIsTrackedAndStopsAtShutdown(t *testing.T) {
	t.Parallel()
	bg := appstate.NewBackground()
	r := New(onePool(t), nil)
	s := newSteps()
	r.wait = s.wait
	bg.SpawnRestartable("sqlite pool health", r.Run)
	<-s.waits
	if got := bg.Unfinished(); len(got) != 1 || got[0] != "sqlite pool health" {
		t.Fatalf("tracked: %v", got)
	}
	bg.Stop()
	if left := bg.WaitFor(5 * time.Second); len(left) != 0 {
		t.Fatalf("still running after shutdown: %v", left)
	}
}

func TestTheLoopWaitsThirtySecondsBetweenChecksAndOnlyProbesWithoutAnIdleConnection(t *testing.T) {
	t.Parallel()
	pool := onePool(t)
	log, buf := logger()
	r := New(pool, log)
	s := newSteps()
	r.wait = s.wait
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	if d := <-s.waits; d != 30*time.Second {
		t.Fatalf("poll %v, want 30s", d)
	}
	if err := pool.Ping(); err != nil {
		t.Fatal(err)
	}
	s.goOn <- true
	<-s.waits
	if buf.String() != "" {
		t.Fatalf("an idle connection means no probe and no warning: %s", buf.String())
	}
	held, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.goOn <- true
	<-s.waits
	if !strings.Contains(buf.String(), "sqlite_pool_health") {
		t.Fatalf("no idle connection and none free: must warn, log: %s", buf.String())
	}
	held.Close()
	cancel()
	<-done
}

func TestTheProbeWaitsFiveSecondsBeforeGivingUp(t *testing.T) {
	t.Parallel()
	pool := onePool(t)
	log, buf := logger()
	r := New(pool, log)
	s := newSteps()
	r.wait = s.wait
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	<-s.waits
	held, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	before := pool.Stats().WaitCount
	go func() {
		for pool.Stats().WaitCount == before {
			runtime.Gosched()
		}
		held.Close()
	}()
	s.goOn <- true
	<-s.waits
	if strings.Contains(buf.String(), "sqlite_pool_health") {
		t.Fatalf("a connection freed well inside the five-second budget must not warn: %s", buf.String())
	}
	cancel()
	<-done
}

func TestAProbeCutShortByShutdownDoesNotWarn(t *testing.T) {
	t.Parallel()
	pool := onePool(t)
	log, buf := logger()
	held, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if Probe(ctx, pool, log, time.Second) {
		t.Fatal("cancelled probe must not report healthy")
	}
	if buf.String() != "" {
		t.Fatalf("shutdown must not warn: %s", buf.String())
	}
}
