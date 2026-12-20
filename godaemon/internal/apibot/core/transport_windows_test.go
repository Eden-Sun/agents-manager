package core

import "testing"

func TestConsecutiveLiveClockReadingsPreserveEventOrder(t *testing.T) {
	clock := NewLiveClock()
	for range 1000 {
		finished := clock.MonoNow()
		edge := clock.MonoNow()
		if edge <= finished || clock.Since(edge) < 0 {
			t.Fatalf("finished=%d edge=%d", finished, edge)
		}
	}
}
