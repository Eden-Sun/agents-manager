package shimrefresh

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestAShutdownDuringTheRetryScheduleStopsWithoutMarkingTheHostStale(t *testing.T) {
	f := newFixture(t, seedRows)
	f.exec.failAll = true
	f.clock.cancelled = true
	f.svc.run(context.Background(), "builder")
	if f.exec.calls != 1 {
		t.Fatalf("attempts = %d, want 1 once the shutdown ends the schedule", f.exec.calls)
	}
	if !reflect.DeepEqual(f.clock.waits, []time.Duration{300 * time.Second}) {
		t.Fatalf("waits = %v, want only the first 5-minute wait", f.clock.waits)
	}
	if len(f.stale) != 0 {
		t.Fatalf("a shutdown must not mark the host stale: %+v", f.stale)
	}
}

func TestARefreshCancelledBeforeItStartsSettlesNothing(t *testing.T) {
	f := newFixture(t, seedRows)
	writeOldShim(t, filepath.Join(botBin(f.home, "b-live"), "herdr"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.svc.run(ctx, "builder")
	if f.exec.calls != 0 {
		t.Fatalf("a cancelled refresh sent %d remote syncs, want none", f.exec.calls)
	}
	if len(f.stale) != 0 {
		t.Fatalf("a cancelled refresh must not record a clear or a stale mark: %+v", f.stale)
	}
}
