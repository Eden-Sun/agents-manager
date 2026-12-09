package schedules

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	lcq "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type hookHost struct {
	*fakeHost
	before     func()
	onAnnounce func()
}

func (h hookHost) BotLock() ports.BotLock { return hookLock{h.fakeHost.lock, h.before} }

func (h hookHost) AnnounceRevoked(ctx context.Context, turnID string, rv lcq.Revoked) {
	if h.onAnnounce != nil {
		h.onAnnounce()
	}
	h.fakeHost.AnnounceRevoked(ctx, turnID, rv)
}

type hookLock struct {
	ports.BotLock
	before func()
}

func (l hookLock) LockBot(ctx context.Context, bot ports.BotID) (ports.BotLockGuard, error) {
	if l.before != nil {
		l.before()
	}
	return l.BotLock.LockBot(ctx, bot)
}

func setFromBase(t *testing.T, store *db.CoreStore, id string) {
	t.Helper()
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), "UPDATE schedules SET from_base = 1 WHERE id = ?", id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func occStatus(t *testing.T, store *db.CoreStore, id string) string {
	t.Helper()
	return scalarStr(t, store, "SELECT status FROM schedule_occurrences WHERE id = ?", id)
}

func TestPatchOfAFromBaseScheduleStillDisablesAndWithdraws(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("每日", "b2", "c-fb-1"))
	setFromBase(t, store, s.ID)
	seedOccurrence(t, store, s, "o-fb")
	off := false
	if _, e := a.Patch(context.Background(), s.ID, PatchInput{Enabled: &off}); e != nil {
		t.Fatalf("disabling a from_base schedule must not be refused: %v %v", e.Status, e.Body)
	}
	if occStatus(t, store, "o-fb") != "cancelled" {
		t.Fatalf("open occurrence not withdrawn: status=%s", occStatus(t, store, "o-fb"))
	}
	name := "改名"
	if _, e := a.Patch(context.Background(), s.ID, PatchInput{Name: &name}); e != nil {
		t.Fatalf("renaming a from_base schedule must not be refused: %v %v", e.Status, e.Body)
	}
}

func TestPatchFromBaseTrueOrBotChangeStillReturnsNotPorted(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("每日", "b2", "c-nb-1"))
	on := true
	_, e := a.Patch(context.Background(), s.ID, PatchInput{FromBase: &on})
	wantStatus(t, e, http.StatusNotImplemented)

	setFromBase(t, store, s.ID)
	b3 := "b3"
	_, e = a.Patch(context.Background(), s.ID, PatchInput{BotID: &b3})
	wantStatus(t, e, http.StatusNotImplemented)
}

func TestPatchBotChangeWithAnOpenOccurrenceIsSchedOpen(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("每日", "b2", "c-open-1"))
	seedOccurrence(t, store, s, "o-open")
	b3 := "b3"
	_, e := a.Patch(context.Background(), s.ID, PatchInput{BotID: &b3})
	wantStatus(t, e, http.StatusConflict)
	if e.Body["error"] != "schedule_open" {
		t.Fatal(e.Body)
	}
}

func TestPatchBotChangeWhenTheScheduleMovedIsScheduleChanged(t *testing.T) {
	r, store, h := newRunner(t, apiSeed)
	s := mustCreateWith(t, store, r, h, dailyInput("每日", "b2", "c-moved-1"))
	fired := false
	r.host = hookHost{fakeHost: h, before: func() {
		if fired {
			return
		}
		fired = true
		if err := store.Write(context.Background(), func(q db.CoreConn) error {
			_, err := q.ExecContext(context.Background(), "UPDATE schedules SET bot_id = 'b3' WHERE id = ?", s.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}}
	a := NewAPI(store, r, h)
	name := "改名"
	_, e := a.Patch(context.Background(), s.ID, PatchInput{Name: &name})
	wantStatus(t, e, http.StatusConflict)
	if e.Body["error"] != "schedule_changed" {
		t.Fatal(e.Body)
	}
}

func mustCreateWith(t *testing.T, store *db.CoreStore, r *Runner, h *fakeHost, in CreateInput) *Schedule {
	t.Helper()
	return mustCreate(t, NewAPI(store, r, h), in)
}

func TestDeleteWithdrawsTheQueuedTurnAndReleasesTheBotLock(t *testing.T) {
	a, r, store, h := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("每日", "b2", "c-del-1"))
	seedOccurrence(t, store, s, "o-del")
	if !enqueue(t, r, "o-del") {
		t.Fatal("enqueue should bind a turn")
	}
	if e := a.Delete(context.Background(), s.ID); e != nil {
		t.Fatalf("delete: %v %v", e.Status, e.Body)
	}
	if len(h.revoked) != 1 || occStatus(t, store, "o-del") != "cancelled" {
		t.Fatalf("queued turn not withdrawn: revoked=%v status=%s", h.revoked, occStatus(t, store, "o-del"))
	}
	g, ok := h.lock.TryLockBot("b2")
	if !ok {
		t.Fatal("bot lock still held after delete")
	}
	g.Unlock()
}

func TestRevocationIsAnnouncedOnlyAfterTheBotLockIsReleased(t *testing.T) {
	r, store, h := newRunner(t, apiSeed)
	freeAtAnnounce := false
	apiHost := hookHost{fakeHost: newFakeHost()}
	apiHost.onAnnounce = func() {
		g, ok := h.lock.TryLockBot("b2")
		if ok {
			freeAtAnnounce = true
			g.Unlock()
		}
	}
	a := NewAPI(store, r, apiHost)
	s := mustCreate(t, a, dailyInput("每日", "b2", "c-order-1"))
	seedOccurrence(t, store, s, "o-order")
	if !enqueue(t, r, "o-order") {
		t.Fatal("enqueue should bind a turn")
	}
	off := false
	if _, e := a.Patch(context.Background(), s.ID, PatchInput{Enabled: &off}); e != nil {
		t.Fatalf("patch: %v %v", e.Status, e.Body)
	}
	if len(apiHost.fakeHost.revoked) != 1 || !freeAtAnnounce {
		t.Fatalf("announced=%d, lock free at announce=%v", len(apiHost.fakeHost.revoked), freeAtAnnounce)
	}
}

func TestPatchRebindAndEnqueueRaceIsSafeUnderTheBotLock(t *testing.T) {
	r, store, _ := newRunner(t, apiSeed)
	a := NewAPI(store, r, newFakeHost())
	s := mustCreate(t, a, dailyInput("每日", "b2", "c-race-1"))
	seedOccurrence(t, store, s, "o-race")
	var wg sync.WaitGroup
	errs := make(chan string, 128)
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			name := fmt.Sprintf("名%d", i)
			if _, e := a.Patch(context.Background(), s.ID, PatchInput{Name: &name}); e != nil && e.Body["error"] != "schedule_changed" {
				errs <- fmt.Sprintf("patch %d: %v %v", i, e.Status, e.Body)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			if _, err := r.EnqueueNow(context.Background(), "o-race"); err != nil {
				errs <- fmt.Sprintf("enqueue %d: %v", i, err)
			}
		}
	}()
	go func() {
		defer wg.Done()
		targets := []string{"b3", "b2"}
		for i := 0; i < 20; i++ {
			if _, e := a.Rebind(context.Background(), "p1", []string{s.ID}, targets[i%2]); e != nil && e.Body["error"] != "schedule_open" && e.Body["error"] != "schedule_changed" {
				errs <- fmt.Sprintf("rebind %d: %v %v", i, e.Status, e.Body)
			}
		}
	}()
	wg.Wait()
	close(errs)
	var all []string
	for m := range errs {
		all = append(all, m)
	}
	if len(all) > 0 {
		t.Fatal(strings.Join(all, "; "))
	}
	if bot := scalarStr(t, store, "SELECT bot_id FROM schedules WHERE id = ?", s.ID); bot != "b2" && bot != "b3" {
		t.Fatalf("schedule left on %q", bot)
	}
}

func TestCreateNameLengthCountsTheUntrimmedText(t *testing.T) {
	a, _, _, _ := newAPI(t, apiSeed)
	long := strings.Repeat("名", maxNameChars)
	in := dailyInput(" "+long, "b2", "c-len-1")
	_, e := a.Create(context.Background(), "p1", in)
	wantStatus(t, e, http.StatusBadRequest)

	in = dailyInput(long, "b2", "c-len-2")
	if _, e := a.Create(context.Background(), "p1", in); e != nil {
		t.Fatalf("exactly %d characters must be accepted: %v %v", maxNameChars, e.Status, e.Body)
	}
	in = dailyInput("  "+strings.Repeat("名", maxNameChars-1)+" ", "b2", "c-len-3")
	_, e = a.Create(context.Background(), "p1", in)
	wantStatus(t, e, http.StatusBadRequest)
}

func TestPatchNameLengthCountsTheTrimmedText(t *testing.T) {
	a, _, _, _ := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("每日", "b2", "c-plen-1"))
	name := " " + strings.Repeat("名", maxNameChars) + " "
	if _, e := a.Patch(context.Background(), s.ID, PatchInput{Name: &name}); e != nil {
		t.Fatalf("patch trims before the length check: %v %v", e.Status, e.Body)
	}
}

func TestSpecJSONKeepsAmpersandsUnescapedSoAnEqualResubmitIsNoChange(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	in := dailyInput("每日", "b2", "c-amp-1")
	in.Spec = SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "09:00", Label: "早&晚<>"}}}
	s := mustCreate(t, a, in)
	if !strings.Contains(s.SpecJSON, "早&晚<>") || strings.Contains(s.SpecJSON, `\u0026`) {
		t.Fatalf("spec_json must keep serde_json bytes: %q", s.SpecJSON)
	}
	_, e := a.Patch(context.Background(), s.ID, PatchInput{Spec: &in.Spec})
	if e != nil {
		t.Fatalf("patch: %v %v", e.Status, e.Body)
	}
	if g := scalarInt(t, store, "SELECT generation FROM schedules WHERE id = ?", s.ID); g != 1 {
		t.Fatalf("identical spec must not bump generation, got %d", g)
	}
}
