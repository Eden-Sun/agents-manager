package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func apiStoreWithDDL(t *testing.T, setup func(*CoreStore), ddls ...string) *CoreStore {
	t.Helper()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	shadow := shadowCopyOf(t, live)
	cs, err := NewCoreStore(openShadowForTest(t, shadow, live))
	if err != nil {
		t.Fatal(err)
	}
	seedAPIFixture(t, cs)
	if setup != nil {
		setup(cs)
	}
	raw, err := sql.Open("sqlite", shadow)
	if err != nil {
		t.Fatal(err)
	}
	for _, ddl := range ddls {
		if _, err := raw.Exec(ddl); err != nil {
			raw.Close()
			t.Fatalf("ddl %q: %v", ddl, err)
		}
	}
	raw.Close()
	return cs
}

func TestIsoInUsesInjectableClock(t *testing.T) {
	t.Parallel()
	fixed := time.Date(2020, 5, 6, 7, 8, 9, 123000000, time.UTC)
	restore := SetNowFunc(func() time.Time { return fixed })
	defer restore()

	if got := Now(); got != "2020-05-06T07:08:09.123Z" {
		t.Fatalf("Now() = %q", got)
	}
	if got := IsoIn(0); got != "2020-05-06T07:08:09.123Z" {
		t.Fatalf("IsoIn(0) = %q", got)
	}
	if got := IsoIn(-3600); got != "2020-05-06T06:08:09.123Z" {
		t.Fatalf("IsoIn(-3600) = %q", got)
	}
	if got := IsoIn(3600); got != "2020-05-06T08:08:09.123Z" {
		t.Fatalf("IsoIn(3600) = %q", got)
	}
	if got := IsoIn(1 << 62); got != "2020-05-06T07:08:09.123Z" {
		t.Fatalf("IsoIn(overflow) = %q", got)
	}
}

func TestIsoInIsOffsetFromNowInTheNowFormat(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	stuckIDs := func(reservedCutoff, staleUnknownCutoff string) map[string]string {
		t.Helper()
		got, err := StuckClaudeAPIBotsInDB(ctx, cs, reservedCutoff, staleUnknownCutoff)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, b := range got {
			out[b.BotID] = b.Reason
		}
		return out
	}
	if got := stuckIDs(future, past); got["a"] != "reserved_attempt_timeout" || len(got) != 1 {
		t.Fatalf("reserved timeout: %v", got)
	}
	if got := stuckIDs(past, past); len(got) != 0 {
		t.Fatalf("owner still in flight must not be stuck: %v", got)
	}
	apiExec(t, cs, "UPDATE api_bot_attempts SET state='unknown', finished_at=? WHERE bot_id='a'", "2020-01-01T00:00:00.000Z")
	if got := stuckIDs(past, past); len(got) != 0 {
		t.Fatalf("fresh unknown attempt must not be stuck: %v", got)
	}
	if got := stuckIDs(past, future); got["a"] != "unknown_attempt_stuck" || len(got) != 1 {
		t.Fatalf("stale unknown attempt: %v", got)
	}
	apiExec(t, cs, "UPDATE turns SET status='completed', completed_at=? WHERE id='ta1'", Now())
	if got := stuckIDs(past, past); got["a"] != "checkpoint_pending_after_owner_exit" {
		t.Fatalf("owner ended with pending checkpoint: %v", got)
	}
}

func TestStuckClaudeAPIBotsQueryFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	past, future := "1970-01-01T00:00:00.000Z", "2100-01-01T00:00:00.000Z"

	t.Run("bots_query_error_returns_error", func(t *testing.T) {
		cs := apiStore(t)
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := StuckClaudeAPIBotsInDB(canceled, cs, future, future); err == nil {
			t.Fatal("expected error when bots table query fails")
		}
	})

	t.Run("attempts_query_error_falls_through_to_session_check", func(t *testing.T) {
		cs := apiStoreWithDDL(t, func(s *CoreStore) {
			f := apiFence()
			if err := APIBotCreate(ctx, s, f, apiCheckpoint(t, false)); err != nil {
				t.Fatal(err)
			}
			if _, err := APIBotReserve(ctx, s, f, apiAttemptData(), apiCheckpoint(t, true), 1000, 10); err != nil {
				t.Fatal(err)
			}
			if err := apiExec(t, s, "UPDATE turns SET status='completed', completed_at=? WHERE id='ta1'", Now()); err != nil {
				t.Fatal(err)
			}
		}, "DROP TABLE api_bot_attempts")
		got, err := StuckClaudeAPIBotsInDB(ctx, cs, future, future)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 || got[0].BotID != "a" || got[0].Reason != "checkpoint_pending_after_owner_exit" {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("sessions_query_error_treats_bot_as_not_stuck", func(t *testing.T) {
		cs := apiStoreWithDDL(t, nil, "DROP TABLE api_bot_attempts", "DROP TABLE api_bot_sessions")
		got, err := StuckClaudeAPIBotsInDB(ctx, cs, past, future)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("expected empty stuck list, got %+v", got)
		}
	})

	t.Run("owner_turn_query_error_treats_owner_as_ended", func(t *testing.T) {
		cs := apiStoreWithDDL(t, func(s *CoreStore) {
			f := apiFence()
			if err := APIBotCreate(ctx, s, f, apiCheckpoint(t, false)); err != nil {
				t.Fatal(err)
			}
			if _, err := APIBotReserve(ctx, s, f, apiAttemptData(), apiCheckpoint(t, true), 1000, 10); err != nil {
				t.Fatal(err)
			}
		}, "DROP TABLE api_bot_attempts", "ALTER TABLE turns RENAME COLUMN status TO status_gone")
		got, err := StuckClaudeAPIBotsInDB(ctx, cs, past, past)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 || got[0].BotID != "a" || got[0].Reason != "checkpoint_pending_after_owner_exit" {
			t.Fatalf("got = %+v", got)
		}
	})
}

func TestAPIBotJSONCanonicalAndStrictDecode(t *testing.T) {
	t.Parallel()
	type payload struct {
		Z   float64         `json:"z"`
		A   json.RawMessage `json:"a"`
		Msg string          `json:"msg"`
	}
	got, err := encodeCanonical(payload{
		Z:   1.50,
		A:   json.RawMessage(`{"z":1e5,"a":1.50}`),
		Msg: "line1\u2028line2\u2029",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "{\"a\":{\"a\":1.5,\"z\":100000.0},\"msg\":\"line1\u2028line2\u2029\",\"z\":1.5}"
	if got != want {
		t.Fatalf("canonical mismatch\n got: %s\nwant: %s", got, want)
	}
	if _, err := decodeJSON(`{"a":1} garbage`); err == nil {
		t.Fatal("decodeJSON must reject trailing garbage")
	}
	if _, err := decodeJSON(`{"a":1} {"b":2}`); err == nil {
		t.Fatal("decodeJSON must reject second JSON value")
	}
}
