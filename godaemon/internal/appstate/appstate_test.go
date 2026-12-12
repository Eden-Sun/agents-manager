package appstate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var (
	_ ports.BotLock      = (*BotLocks)(nil)
	_ ports.BotLockGuard = (*botLockGuard)(nil)
	_ ports.BgTasks      = (*State)(nil)
	_ ports.BgTasks      = (*Background)(nil)
)

func lockOrFail(t *testing.T, l *BotLocks, bot string) ports.BotLockGuard {
	t.Helper()
	g, err := l.LockBot(context.Background(), bot)
	if err != nil {
		t.Fatalf("LockBot(%s): %v", bot, err)
	}
	return g
}

func TestBotLockSerializesSameBotAndAllowsOthers(t *testing.T) {
	l := NewBotLocks()
	g := lockOrFail(t, l, "a")
	if !g.Held() || g.BotID() != "a" {
		t.Fatalf("guard not held or wrong bot: held=%v bot=%s", g.Held(), g.BotID())
	}
	lockOrFail(t, l, "b").Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := l.LockBot(ctx, "a"); err == nil {
		t.Fatal("second LockBot on held bot returned without waiting")
	}

	acquired := make(chan ports.BotLockGuard, 1)
	go func() {
		if w, err := l.LockBot(context.Background(), "a"); err == nil {
			acquired <- w
		}
	}()
	g.Unlock()
	g.Unlock()
	if g.Held() {
		t.Fatal("guard still held after Unlock")
	}
	select {
	case w := <-acquired:
		w.Unlock()
	case <-time.After(2 * time.Second):
		t.Fatal("waiter not woken after Unlock")
	}
}

func TestBotLockCancelWhileWaitingReleasesSlot(t *testing.T) {
	l := NewBotLocks()
	g := lockOrFail(t, l, "a")
	defer g.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := l.LockBot(ctx, "a")
		errc <- err
	}()
	time.Sleep(10 * time.Millisecond)
	cancel()
	err := <-errc
	var pe *ports.PortError
	if !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("want PortUnavailable, got %v", err)
	}
	if s := l.slots["a"]; s.refs != 1 {
		t.Fatalf("refs after cancelled waiter = %d, want 1 (holder only)", s.refs)
	}
}

func TestBotLockRejectsCancelledContextUpFront(t *testing.T) {
	l := NewBotLocks()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.LockBot(ctx, "a"); err == nil {
		t.Fatal("cancelled context acquired a lock")
	}
	if s, ok := l.slots["a"]; ok && s.refs != 0 {
		t.Fatalf("cancelled acquire left refs = %d", s.refs)
	}
}

func TestBotLockRetainDropsOnlyDeadUnheldSlots(t *testing.T) {
	l := NewBotLocks()
	lockOrFail(t, l, "gone").Unlock()
	lockOrFail(t, l, "kept").Unlock()
	held := lockOrFail(t, l, "held")

	l.Retain([]ports.BotID{"kept"})

	if _, ok := l.slots["gone"]; ok {
		t.Fatal("dead idle slot survived Retain")
	}
	if _, ok := l.slots["kept"]; !ok {
		t.Fatal("live slot was dropped")
	}
	if _, ok := l.slots["held"]; !ok {
		t.Fatal("held slot was dropped while held")
	}

	held.Unlock()
	l.Retain(nil)
	if len(l.slots) != 0 {
		t.Fatalf("after release and Retain(nil), %d slots remain", len(l.slots))
	}
}

func TestBackgroundJoinsTasksAndStopCancelsThem(t *testing.T) {
	b := NewBackground()
	var mu sync.Mutex
	finished := 0
	for i := 0; i < 3; i++ {
		b.Go(context.Background(), "sweep", func(ctx context.Context) {
			<-ctx.Done()
			mu.Lock()
			finished++
			mu.Unlock()
		})
	}
	select {
	case <-b.Shutdown():
		t.Fatal("shutdown closed before Stop")
	default:
	}
	b.Stop()
	<-b.Shutdown()
	b.Wait()
	mu.Lock()
	defer mu.Unlock()
	if finished != 3 {
		t.Fatalf("finished = %d, want 3", finished)
	}
}

func TestBackgroundCallerContextCancelsOnlyItsTask(t *testing.T) {
	b := NewBackground()
	ctx, cancel := context.WithCancel(context.Background())
	cancelled := make(chan struct{})
	b.Go(ctx, "scoped", func(task context.Context) {
		<-task.Done()
		close(cancelled)
	})
	cancel()
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("caller context cancel did not reach the task")
	}
	b.Wait()
	if b.root.Err() != nil {
		t.Fatal("root shut down by a single task's context")
	}
	b.Stop()
}

func TestTimerGensArmCancelFinish(t *testing.T) {
	g := NewTimerGens()
	first := g.Arm("run-1")
	if !g.IsCurrent("run-1", first) {
		t.Fatal("freshly armed generation not current")
	}
	second := g.Arm("run-1")
	if second == first || g.IsCurrent("run-1", first) || !g.IsCurrent("run-1", second) {
		t.Fatal("re-arm did not supersede the earlier generation")
	}
	g.Finish("run-1", first)
	if !g.IsCurrent("run-1", second) {
		t.Fatal("Finish with a stale generation removed the current timer")
	}
	g.Finish("run-1", second)
	if _, ok := g.Current("run-1"); ok {
		t.Fatal("Finish with the current generation left the entry")
	}
	third := g.Arm("run-2")
	g.Cancel("run-2")
	if g.IsCurrent("run-2", third) {
		t.Fatal("Cancel left the timer current")
	}
}

func TestStartupWaitReadyBlocksUntilReady(t *testing.T) {
	s := NewStartup()
	if !s.IsReady() {
		t.Fatal("default must be ready (Rust AtomicBool::new(true))")
	}
	if err := s.WaitReady(context.Background()); err != nil {
		t.Fatalf("WaitReady on ready state: %v", err)
	}

	s.SetReady(false)
	if s.IsReady() {
		t.Fatal("SetReady(false) not visible")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := s.WaitReady(ctx); err == nil {
		t.Fatal("WaitReady returned while not ready")
	}

	done := make(chan error, 1)
	go func() { done <- s.WaitReady(context.Background()) }()
	time.Sleep(10 * time.Millisecond)
	s.SetReady(true)
	s.SetReady(true)
	if err := <-done; err != nil {
		t.Fatalf("WaitReady after SetReady(true): %v", err)
	}
}

func TestStateBootIDAndDefaults(t *testing.T) {
	if got := New("boot-x").BootID(); got != "boot-x" {
		t.Fatalf("BootID = %q", got)
	}
	a, b := New("").BootID(), New("").BootID()
	if a == "" || a == b {
		t.Fatalf("generated boot ids must be non-empty and distinct: %q %q", a, b)
	}
	s := New("x")
	if s.PortMode() != ports.ModeLive || !s.Startup.IsReady() {
		t.Fatal("State defaults wrong")
	}
}

func TestDaemonBootIDIsStableAndUniqueAcrossProcesses(t *testing.T) {
	boot := Daemon().BootID()
	if again := Daemon().BootID(); again != boot {
		t.Fatalf("boot ID changed within a process: %q != %q", again, boot)
	}
	const childArg = "print-daemon-boot-id"
	if os.Args[len(os.Args)-1] == childArg {
		fmt.Println(boot)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), exe, "-test.run=^TestDaemonBootIDIsStableAndUniqueAcrossProcesses$", "--", childArg).CombinedOutput()
	if err != nil {
		t.Fatalf("second process failed: %v: %s", err, out)
	}
	other, _, _ := strings.Cut(string(out), "\n")
	if other == boot {
		t.Fatalf("two processes shared the boot ID %q", boot)
	}
	ulid := regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Z]{25}$`)
	if !ulid.MatchString(boot) || !ulid.MatchString(other) {
		t.Fatalf("expected two ULIDs, got %q and %q", boot, other)
	}
}
