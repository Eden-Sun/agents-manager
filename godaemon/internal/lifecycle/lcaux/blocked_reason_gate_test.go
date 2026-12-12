package lcaux

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestTheBlockedReasonIsCarriedOnlyWhileTheRunIsBlocked(t *testing.T) {
	clock := portstest.NewFakeClock(time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC).UnixMilli())
	counts := NewBackgroundCounts(clock)
	id := "run-1"
	for _, tc := range []struct {
		status string
		want   any
	}{
		{"blocked", "permission"},
		{"working", nil},
		{"idle", nil},
	} {
		r := db.NewRun("run-1", "b1", "running", "2026-10-02T11:00:00.000Z")
		r.AgentStatus = tc.status
		got, err := RunJSON(counts, clock, stubOverlay{blockedReason: "permission"}, r, &id)
		if err != nil {
			t.Fatal(err)
		}
		if got["blocked_reason"] != tc.want {
			t.Fatalf("status %s: blocked_reason=%v, want %v", tc.status, got["blocked_reason"], tc.want)
		}
	}
}
