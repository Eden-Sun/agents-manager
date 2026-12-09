package db

import (
	"context"
	"reflect"
	"testing"
)

func TestUpdateRestartScheduleListAndCancel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	added, err := ScheduleUpdateRestart(ctx, cs, []string{"a", "missing", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(added, []string{"a", "b"}) {
		t.Fatalf("added = %v", added)
	}
	again, err := ScheduleUpdateRestart(ctx, cs, []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Fatalf("already scheduled bot must not be re-added: %v", again)
	}
	var list []string
	var scheduled bool
	if err := cs.Read(func(q CoreConn) error {
		var err error
		if list, err = ListUpdateRestart(ctx, q); err != nil {
			return err
		}
		scheduled, err = IsUpdateRestartScheduled(ctx, q, "a")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(list, []string{"a", "b"}) || !scheduled {
		t.Fatalf("list = %v scheduled = %v", list, scheduled)
	}
	cleared, err := ClearUpdateRestart(ctx, cs, "a")
	if err != nil || !cleared {
		t.Fatalf("clear a = %v (%v)", cleared, err)
	}
	if cleared, err := ClearUpdateRestart(ctx, cs, "a"); err != nil || cleared {
		t.Fatalf("second clear = %v (%v)", cleared, err)
	}
	if err := CancelUpdateRestart(ctx, cs, []string{"b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ScheduleUpdateRestart(ctx, cs, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := CancelUpdateRestart(ctx, cs, nil); err != nil {
		t.Fatal(err)
	}
	if err := cs.Read(func(q CoreConn) error {
		list, err = ListUpdateRestart(ctx, q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("empty cancel must clear everything: %v", list)
	}
}

func TestUpdateRestartListHidesDeletedBots(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	if _, err := ScheduleUpdateRestart(ctx, cs, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	apiExec(t, cs, "UPDATE bots SET deleted_at=? WHERE id='a'", Now())
	var list []string
	if err := cs.Read(func(q CoreConn) error {
		var err error
		list, err = ListUpdateRestart(ctx, q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(list, []string{"b"}) {
		t.Fatalf("list = %v", list)
	}
	added, err := ScheduleUpdateRestart(ctx, cs, []string{"a"})
	if err != nil || len(added) != 0 {
		t.Fatalf("deleted bot must not be scheduled: %v (%v)", added, err)
	}
}

func TestUpdateRestartScheduleCommitsEachRowIndependently(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStoreWithDDL(t, nil, `CREATE TRIGGER fail_update_restart_b BEFORE INSERT ON bot_update_restart WHEN NEW.bot_id = 'b' BEGIN SELECT RAISE(FAIL, 'injected b failure'); END`)
	if _, err := ScheduleUpdateRestart(ctx, cs, []string{"a", "b"}); err == nil {
		t.Fatal("expected failure on bot b")
	}
	var aScheduled, bScheduled bool
	if err := cs.Read(func(q CoreConn) error {
		var err error
		if aScheduled, err = IsUpdateRestartScheduled(ctx, q, "a"); err != nil {
			return err
		}
		bScheduled, err = IsUpdateRestartScheduled(ctx, q, "b")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !aScheduled || bScheduled {
		t.Fatalf("expected earlier row a preserved and failing row b absent: a=%v b=%v", aScheduled, bScheduled)
	}
}
