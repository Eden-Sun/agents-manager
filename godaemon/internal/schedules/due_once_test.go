package schedules

import (
	"context"
	"sync"
	"testing"
)

func TestOneDueTimeIsRunOnceHoweverManyTicksSeeIt(t *testing.T) {
	r, store, _ := newRunner(t, baseSeed)
	due := "2026-12-02T08:59:00.000Z"
	s := seedSchedule(t, store, "s1")
	exec(t, store, "UPDATE schedules SET next_due = ? WHERE id = 's1'", due)
	s.NextDue = &due
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := r.Materialize(context.Background(), *s, "2026-12-02T09:00:30.000Z"); err != nil {
				t.Error(err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM schedule_occurrences WHERE schedule_id = 's1'"); n != 1 {
		t.Fatalf("occurrences = %d", n)
	}
	if n := scalarInt(t, store, "SELECT COALESCE(SUM(merged_count), 0) FROM schedule_occurrences"); n != 0 {
		t.Fatalf("the same due time was counted %d more times", n)
	}
	if got := scalarStr(t, store, "SELECT next_due FROM schedules WHERE id = 's1'"); got <= due {
		t.Fatalf("next due = %s", got)
	}
	for range 3 {
		if err := r.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM turns"); n != 1 {
		t.Fatalf("turns = %d", n)
	}
}
