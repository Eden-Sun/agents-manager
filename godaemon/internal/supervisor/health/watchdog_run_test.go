package health

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func TestAnUnreadableLivenessIsNotAnOutage(t *testing.T) {
	s := healthShadowStore(t)
	setManager(t, s, "mgr")
	f := newFakeWatch(s)
	f.liveErr = errors.New("runs unreadable")
	WatchdogTick(context.Background(), s, f.runtime())
	sup := mustSupervisor(t, s)
	if sup.WatchdogNextAt != nil || sup.WatchdogAttempts != 0 {
		t.Fatalf("unreadable liveness scheduled a restart: next=%v attempts=%d", sup.WatchdogNextAt, sup.WatchdogAttempts)
	}
	if sup.WatchdogGaveUpAt != nil {
		t.Fatal("unreadable liveness marked the watchdog as gave-up")
	}
	f.liveErr = nil
	f.liveness = "busy"
	WatchdogTick(context.Background(), s, f.runtime())
	if mustSupervisor(t, s).WatchdogNextAt != nil {
		t.Fatal("a live manager after recovery must not get a restart scheduled")
	}
}

func TestAFailedInboxWriteIsRetriedUntilExactlyOneEventExists(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	mustSupervisor(t, s)
	f := newFakeWatch(s)
	rt := f.runtime()

	f.inboxBroken = true
	ReportGaveUp(ctx, s, rt, GaveUpManager, "boom")
	f.inboxBroken = false

	sup := mustSupervisor(t, s)
	if sup.WatchdogGaveUpAt == nil {
		t.Fatal("the marker must be written even when the inbox write fails")
	}
	if n := len(inboxRows(t, s, "watchdog_gave_up")); n != 0 {
		t.Fatalf("the failing round must not leave an event, got %d", n)
	}
	for range 3 {
		ReportGaveUp(ctx, s, rt, GaveUpManager, "boom")
	}
	rows := inboxRows(t, s, "watchdog_gave_up")
	if len(rows) != 1 || rows[0].key != "watchdog:gave_up:"+*sup.WatchdogGaveUpAt {
		t.Fatalf("want exactly one event keyed by the marker time, got %+v", rows)
	}
}

func TestGaveUpEventKeyKindAndPayloadSnapshot(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	mustSupervisor(t, s)
	f := newFakeWatch(s)
	ReportGaveUp(ctx, s, f.runtime(), GaveUpManager, "boom")
	at := *mustSupervisor(t, s).WatchdogGaveUpAt

	rows := inboxRows(t, s, "watchdog_gave_up")
	if len(rows) != 1 {
		t.Fatalf("want one event, got %d", len(rows))
	}
	if rows[0].key != "watchdog:gave_up:"+at || rows[0].kind != "watchdog_gave_up" {
		t.Fatalf("key/kind = %q/%q", rows[0].key, rows[0].kind)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(rows[0].payload), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"attempts":   float64(MaxAttempts),
		"why":        "boom",
		"gave_up_at": at,
		"action":     "手動 `bin/agm supervisor-start`；自動重試不會再發生，直到有人重新啟動它",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("payload = %#v\nwant    %#v", got, want)
	}
	if len(f.events) != 1 || f.events[0] != "supervisor_changed" {
		t.Fatalf("events = %v", f.events)
	}
}

func TestFailedStartsOverTheStoreEndInGiveUpOnce(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	setManager(t, s, "mgr")
	f := newFakeWatch(s)
	f.liveness = "stopped"
	f.startErr = errors.New("cli exited")
	for range 20 {
		WatchdogTick(ctx, s, f.runtime())
		f.clock.Advance(301 * time.Second)
	}
	sup := mustSupervisor(t, s)
	if sup.WatchdogAttempts != MaxAttempts {
		t.Fatalf("attempts = %d, want %d", sup.WatchdogAttempts, MaxAttempts)
	}
	if f.starts != int(MaxAttempts) {
		t.Fatalf("starts = %d, want %d: a gave-up watchdog must not keep starting", f.starts, MaxAttempts)
	}
	if sup.WatchdogNextAt != nil || sup.WatchdogGaveUpAt == nil {
		t.Fatalf("next=%v gave_up=%v", sup.WatchdogNextAt, sup.WatchdogGaveUpAt)
	}
	if n := len(inboxRows(t, s, "watchdog_gave_up")); n != 1 {
		t.Fatalf("want one gave-up event, got %d", n)
	}
}

func TestClassifyRoutesAndRepeatBackoff(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	push := func(key, reason string) {
		t.Helper()
		if _, _, err := supervisorinbox.PushInbox(ctx, s, key, "ops_alert", nil, nil, nil,
			map[string]any{"source": "daemon", "reason": reason, "subject": ""}); err != nil {
			t.Fatal(err)
		}
	}
	push("a1", "swap")
	push("a2", "swap")
	push("a3", "other")
	n, err := Classify(ctx, s)
	if err != nil || n != 3 {
		t.Fatalf("Classify = %d, %v; want 3, nil", n, err)
	}
	type got struct {
		key, role string
		wake      int64
	}
	var rows []got
	if err := s.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, "SELECT event_key, role, wake FROM supervisor_inbox WHERE kind='ops_alert' ORDER BY created_at ASC, rowid ASC")
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var g got
			if err := r.Scan(&g.key, &g.role, &g.wake); err != nil {
				return err
			}
			rows = append(rows, g)
		}
		return r.Err()
	}); err != nil {
		t.Fatal(err)
	}
	want := []got{{"a1", "patrol", 1}, {"a2", "patrol", 0}, {"a3", "patrol", 1}}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("classified = %+v\nwant        %+v", rows, want)
	}
}
