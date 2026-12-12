package changelogtext

import (
	"context"
	"errors"
	"io/fs"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type settleFS struct {
	ports.LocalFS
	readDir  func(context.Context) error
	readFile func(context.Context) error
	write    func(context.Context, []byte) error
}

func (f *settleFS) ReadDir(ctx context.Context, path string) ([]fs.DirEntry, error) {
	if f.readDir != nil {
		if err := f.readDir(ctx); err != nil {
			return nil, err
		}
	}
	return f.LocalFS.ReadDir(ctx, path)
}
func (f *settleFS) ReadFile(ctx context.Context, path string, n int64) ([]byte, error) {
	if f.readFile != nil {
		if err := f.readFile(ctx); err != nil {
			return nil, err
		}
	}
	return f.LocalFS.ReadFile(ctx, path, n)
}
func (f *settleFS) WriteFileAtomic(ctx context.Context, path string, raw []byte, mode fs.FileMode) error {
	if f.write != nil {
		if err := f.write(ctx, raw); err != nil {
			return err
		}
	}
	return f.LocalFS.WriteFileAtomic(ctx, path, raw, mode)
}
func oldBusy(b *bed) string {
	b.t.Helper()
	b.script(waitsFor(nil))
	fp := b.post(whole).Fingerprint
	synctest.Wait()
	b.restart()
	return fp
}

func TestSettleSurvivesFirstRequestCancellation(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		fp := oldBusy(b)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		disk := &settleFS{LocalFS: b.svc.Files}
		disk.readDir = func(work context.Context) error {
			disk.readDir = nil
			cancel()
			if work.Err() != nil {
				return work.Err()
			}
			return nil
		}
		b.svc.Files = disk
		b.svc.Get(ctx, whole)
		got := b.get(whole)
		if got.failure() != "interrupted//restart" || b.onDisk(fp).last().State != stateInterrupted {
			t.Fatalf("after cancellation: %s", got.raw)
		}
		b.script(good)
		b.post(whole)
		b.wantSent(2, "resending after recovery")
	})
}

func TestFailedSettleIsRetriedAndPrunedOnlyAfterSuccess(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		fp := oldBusy(b)
		var attempts atomic.Int32
		disk := &settleFS{LocalFS: b.svc.Files}
		disk.write = func(context.Context, []byte) error {
			if attempts.Add(1) == 1 {
				return errors.New("injected write failure")
			}
			return nil
		}
		b.svc.Files = disk
		spawn := b.svc.Spawn
		var prunes atomic.Int32
		b.svc.Spawn = func(run func(context.Context)) { prunes.Add(1); spawn(run) }
		first := b.get(whole)
		if first.Status != "in_flight" || b.svc.settled || attempts.Load() != 1 {
			t.Fatalf("first %s settled=%v writes=%d", first.raw, b.svc.settled, attempts.Load())
		}
		synctest.Wait()
		if prunes.Load() != 0 {
			t.Fatalf("pruned after failed recovery: %d", prunes.Load())
		}
		second := b.get(whole)
		synctest.Wait()
		if second.failure() != "interrupted//restart" || b.onDisk(fp).last().State != stateInterrupted || !b.svc.settled || prunes.Load() != 1 {
			t.Fatalf("second %s settled=%v prunes=%d", second.raw, b.svc.settled, prunes.Load())
		}
		b.get(whole)
		synctest.Wait()
		if prunes.Load() != 1 {
			t.Fatalf("prune repeated: %d", prunes.Load())
		}
	})
}

func TestFailedSettleDoesNotInterruptWorkStartedInThisProcess(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		oldBusy(b)
		b.seed("codex", notes)
		b.set(func(c *config.ChangelogTranslateCfg) { c.MaxInFlight = 3 })
		var attempts atomic.Int32
		disk := &settleFS{LocalFS: b.svc.Files}
		disk.readDir = func(context.Context) error {
			if attempts.Add(1) == 1 {
				return errors.New("injected directory failure")
			}
			return nil
		}
		b.svc.Files = disk
		spawn := b.svc.Spawn
		var spawns atomic.Int32
		b.svc.Spawn = func(run func(context.Context)) { spawns.Add(1); spawn(run) }
		release := make(chan struct{})
		b.script(waitsFor(release))
		q := Query{Kind: "codex", Host: "local", From: "2.1.3", To: "2.1.5"}
		first := b.post(q)
		synctest.Wait()
		if first.Status != "in_flight" || !b.svc.started || b.svc.settled {
			t.Fatalf("first %s started=%v settled=%v", first.raw, b.svc.started, b.svc.settled)
		}
		if spawns.Load() != 1 {
			t.Fatalf("pruned without successful recovery: %d", spawns.Load())
		}
		for range 2 {
			if got := b.get(q); got.Status != "in_flight" {
				t.Fatalf("running job changed: %s", got.raw)
			}
		}
		close(release)
		synctest.Wait()
		if got := b.get(q); got.Status != "completed" {
			t.Fatalf("completed: %s", got.raw)
		}
		b.wantSent(2, "old and current process")
		if spawns.Load() != 3 {
			t.Fatalf("expected one translation and two prunes after recovery and completion: %d", spawns.Load())
		}
	})
}

func TestCancellationBetweenReservationAndSendKeepsOneCompleteRecord(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var writes atomic.Int32
		disk := &settleFS{LocalFS: b.svc.Files}
		disk.write = func(work context.Context, raw []byte) error {
			if writes.Add(1) == 1 {
				cancel()
			}
			return work.Err()
		}
		b.svc.Files = disk
		release := make(chan struct{})
		b.script(waitsFor(release))
		out := b.read(b.svc.Post(ctx, whole))
		synctest.Wait()
		if out.Status != "in_flight" || writes.Load() != 2 {
			t.Fatalf("reply=%s writes=%d", out.raw, writes.Load())
		}
		if a := b.onDisk(out.Fingerprint).last(); a.State != stateInFlight || !a.Sent {
			t.Fatalf("record=%+v", a)
		}
		if got := b.get(whole); got.Status != "in_flight" {
			t.Fatalf("repeat: %s", got.raw)
		}
		b.wantSent(1, "canceled request and repeat")
		close(release)
		synctest.Wait()
		if got := b.get(whole); got.Status != "completed" {
			t.Fatalf("completed: %s", got.raw)
		}
	})
}

func TestCancellationAndFailedSecondWriteRecordsNotSent(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var writes atomic.Int32
		disk := &settleFS{LocalFS: b.svc.Files}
		disk.write = func(work context.Context, raw []byte) error {
			n := writes.Add(1)
			if n == 1 {
				cancel()
			}
			if n == 2 {
				return errors.New("injected second write failure")
			}
			return work.Err()
		}
		b.svc.Files = disk
		out := b.read(b.svc.Post(ctx, whole))
		synctest.Wait()
		if out.failure() != "interrupted//not_sent" || writes.Load() != 3 {
			t.Fatalf("reply=%s writes=%d", out.raw, writes.Load())
		}
		if a := b.onDisk(out.Fingerprint).last(); a.State != stateInterrupted || a.Sent {
			t.Fatalf("record=%+v", a)
		}
		b.wantSent(0, "second write failed")
	})
}

func TestSettleReadFailuresRemainRetryable(t *testing.T) {
	for _, op := range []string{"directory", "file"} {
		t.Run(op, func(t *testing.T) {
			onBed(t, func(t *testing.T, b *bed) {
				oldBusy(b)
				disk := &settleFS{LocalFS: b.svc.Files}
				if op == "directory" {
					disk.readDir = func(context.Context) error { disk.readDir = nil; return errors.New("directory failure") }
				} else {
					disk.readFile = func(context.Context) error { disk.readFile = nil; return errors.New("read failure") }
				}
				b.svc.Files = disk
				first := b.get(whole)
				if b.svc.settled || first.Status != "in_flight" {
					t.Fatalf("first %s settled=%v", first.raw, b.svc.settled)
				}
				second := b.get(whole)
				if !b.svc.settled || second.failure() != "interrupted//restart" {
					t.Fatalf("second %s settled=%v", second.raw, b.svc.settled)
				}
			})
		})
	}
}

func TestSettleTimeoutDoesNotBlockTheRequest(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		oldBusy(b)
		disk := &settleFS{LocalFS: b.svc.Files}
		disk.readDir = func(ctx context.Context) error { disk.readDir = nil; <-ctx.Done(); return ctx.Err() }
		b.svc.Files = disk
		start := time.Now()
		first := b.get(whole)
		if elapsed := time.Since(start); elapsed != 10*time.Second {
			t.Fatalf("recovery took %s", elapsed)
		}
		if b.svc.settled || first.Status != "in_flight" {
			t.Fatalf("first %s settled=%v", first.raw, b.svc.settled)
		}
		second := b.get(whole)
		if !b.svc.settled || second.failure() != "interrupted//restart" {
			t.Fatalf("second %s settled=%v", second.raw, b.svc.settled)
		}
	})
}

func TestTimedOutSecondWriteStillRecordsNotSent(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		var writes atomic.Int32
		disk := &settleFS{LocalFS: b.svc.Files}
		disk.write = func(work context.Context, raw []byte) error {
			if writes.Add(1) == 2 {
				<-work.Done()
				return work.Err()
			}
			return work.Err()
		}
		b.svc.Files = disk
		out := b.post(whole)
		if out.failure() != "interrupted//not_sent" || writes.Load() != 3 {
			t.Fatalf("reply=%s writes=%d", out.raw, writes.Load())
		}
		if a := b.onDisk(out.Fingerprint).last(); a.State != stateInterrupted || a.Sent {
			t.Fatalf("record=%+v", a)
		}
		b.wantSent(0, "timed out before send")
	})
}
