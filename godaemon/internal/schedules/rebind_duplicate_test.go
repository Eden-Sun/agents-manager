package schedules

import (
	"context"
	"net/http"
	"testing"
)

func TestRebindRefusesTheSameScheduleGivenByIDAndByCode(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("甲", "b2", "k-dup"))
	_, e := a.Rebind(context.Background(), "p1", []string{s.ID, getSched(t, store, s.ID).Code()}, "b3")
	wantStatus(t, e, http.StatusBadRequest)
	if got := getSched(t, store, s.ID); got.BotID != "b2" || got.Generation != 1 {
		t.Fatalf("a refused batch must not move the schedule: %+v", got)
	}
}
