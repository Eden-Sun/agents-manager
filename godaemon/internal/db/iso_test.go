package db

import (
	"context"
	"testing"
	"time"
)

func TestIsoInIsOffsetFromNowInTheNowFormat(t *testing.T) {
	before := time.Now().UTC().Add(-time.Second)
	got, err := time.Parse(isoLayout, IsoIn(3600))
	if err != nil {
		t.Fatal(err)
	}
	if d := got.Sub(before); d < 3599*time.Second || d > 3602*time.Second {
		t.Fatalf("IsoIn(3600) is %v from now", d)
	}
	if IsoIn(-1) >= IsoIn(0) {
		t.Fatal("negative offset must be earlier")
	}
	if len(IsoIn(0)) != len(Now()) {
		t.Fatalf("format differs from Now(): %q vs %q", IsoIn(0), Now())
	}
	if _, err := time.Parse(isoLayout, IsoIn(1<<62)); err != nil {
		t.Fatalf("out-of-range offset must fall back to now: %v", err)
	}
}

func TestStuckClaudeAPIBotsDetectsEachReason(t *testing.T) {
	ctx := context.Background()
	cs := apiStore(t)
	f := apiFence()
	if err := APIBotCreate(ctx, cs, f, apiCheckpoint(t, false)); err != nil {
		t.Fatal(err)
	}
	if _, err := APIBotReserve(ctx, cs, f, apiAttemptData(), apiCheckpoint(t, true), 1000, 10); err != nil {
		t.Fatal(err)
	}
	past, future := "1970-01-01T00:00:00.000Z", "2100-01-01T00:00:00.000Z"
	stuckIDs := func(reservedCutoff string) map[string]string {
		t.Helper()
		got, err := StuckClaudeAPIBotsInDB(ctx, cs, reservedCutoff, past)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, b := range got {
			out[b.BotID] = b.Reason
		}
		return out
	}
	if got := stuckIDs(future); got["a"] != "reserved_attempt_timeout" || len(got) != 1 {
		t.Fatalf("reserved timeout: %v", got)
	}
	if got := stuckIDs(past); len(got) != 0 {
		t.Fatalf("owner still in flight must not be stuck: %v", got)
	}
	apiExec(t, cs, "UPDATE turns SET status='completed', completed_at=? WHERE id='ta1'", Now())
	if got := stuckIDs(past); got["a"] != "checkpoint_pending_after_owner_exit" {
		t.Fatalf("owner ended with pending checkpoint: %v", got)
	}
}
