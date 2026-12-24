package schedules

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const apiSeed = baseSeed + `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES ('b2','p1','b2','claude','tok2','2026-01-01T00:00:00.000Z','scheduler');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES ('b3','p1','b3','claude','tok3','2026-01-01T00:00:00.000Z','scheduler');
INSERT INTO projects (id, path, label, created_at) VALUES ('p2','/p2','p2','2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES ('bx','p2','bx','claude','tokx','2026-01-01T00:00:00.000Z','scheduler');`

func newAPI(t *testing.T, seed string) (*API, *Runner, *db.CoreStore, *fakeHost) {
	t.Helper()
	r, store, h := newRunner(t, seed)
	return NewAPI(store, r, h), r, store, h
}

func dailyInput(name, bot, crid string) CreateInput {
	return CreateInput{
		ClientRequestID: crid, Name: name, Prompt: "請整理進度", BotID: bot, TZ: "UTC",
		Spec:   SpecIn{Mode: "daily", Time: strPtr("09:00")},
		Notify: "failure", RetryCount: 2, RetryIntervalMins: 1, RetryDeadlineMins: 10080,
	}
}

func mustCreate(t *testing.T, a *API, in CreateInput) *Schedule {
	t.Helper()
	s, e := a.Create(context.Background(), "p1", in)
	if e != nil {
		t.Fatalf("create: %v %v", e.Status, e.Body)
	}
	return s
}

func wantStatus(t *testing.T, e *apierr.Error, status int) {
	t.Helper()
	if e == nil || e.Status != status {
		t.Fatalf("want status %d, got %+v", status, e)
	}
}

func TestCreateWithSameKeyAndContentReturnsOriginalAndDifferentContentConflicts(t *testing.T) {
	a, _, _, _ := newAPI(t, apiSeed)
	first := mustCreate(t, a, dailyInput("早報", "b2", "k1"))
	again := mustCreate(t, a, dailyInput("早報", "b2", "k1"))
	if again.ID != first.ID {
		t.Fatalf("same key and content must return the original: %s vs %s", again.ID, first.ID)
	}
	changed := dailyInput("早報", "b2", "k1")
	changed.Prompt = "別的內容"
	_, e := a.Create(context.Background(), "p1", changed)
	wantStatus(t, e, http.StatusConflict)
}

func TestCreateRefusesABotFromAnotherProject(t *testing.T) {
	a, _, _, _ := newAPI(t, apiSeed)
	_, e := a.Create(context.Background(), "p1", dailyInput("早報", "bx", "k2"))
	wantStatus(t, e, http.StatusBadRequest)
}

func TestCreateRefusesANonDedicatedBot(t *testing.T) {
	a, _, _, _ := newAPI(t, apiSeed)
	_, e := a.Create(context.Background(), "p1", dailyInput("早報", "b1", "k3"))
	wantStatus(t, e, http.StatusBadRequest)
	if !strings.Contains(e.Body["reason"].(string), "schedule_bot_not_dedicated") {
		t.Fatalf("reason: %v", e.Body)
	}
}

func TestSchedulesOnOneDedicatedBotAreShared(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	s1 := mustCreate(t, a, dailyInput("甲", "b2", "k4"))
	s2 := mustCreate(t, a, dailyInput("乙", "b2", "k5"))
	if s1.BotID != "b2" || s2.BotID != "b2" || s1.ID == s2.ID {
		t.Fatalf("both schedules should bind b2: %+v %+v", s1, s2)
	}
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM schedules WHERE bot_id = 'b2'"); n != 2 {
		t.Fatalf("want 2 schedules on b2, got %d", n)
	}
}

func TestClearAfterRoundTripsThroughCreateGetAndPatch(t *testing.T) {
	a, _, _, _ := newAPI(t, apiSeed)
	in := dailyInput("清", "b2", "k6")
	in.ClearAfter = true
	s := mustCreate(t, a, in)
	v, e := a.View(context.Background(), s.ID)
	if e != nil || v["clear_after"] != true {
		t.Fatalf("get clear_after: %v %v", e, v["clear_after"])
	}
	off := false
	pv, e := a.Patch(context.Background(), s.ID, PatchInput{ClearAfter: &off})
	if e != nil || pv["clear_after"] != false {
		t.Fatalf("patch clear_after off: %v %v", e, pv["clear_after"])
	}
}

func TestClearAfterIsPartOfTheCreateKeyFingerprint(t *testing.T) {
	a, _, _, _ := newAPI(t, apiSeed)
	mustCreate(t, a, dailyInput("清", "b2", "k7"))
	in := dailyInput("清", "b2", "k7")
	in.ClearAfter = true
	_, e := a.Create(context.Background(), "p1", in)
	wantStatus(t, e, http.StatusConflict)
}

func TestRunReplayWithTheSameKeyReturnsTheSameOccurrence(t *testing.T) {
	a, _, _, _ := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("手動", "b2", "k8"))
	first, e := a.RunNow(context.Background(), s.ID, RunInput{ClientRequestID: "run-1"})
	if e != nil {
		t.Fatalf("run: %v", e.Body)
	}
	second, e := a.RunNow(context.Background(), s.ID, RunInput{ClientRequestID: "run-1"})
	if e != nil {
		t.Fatalf("replay: %v", e.Body)
	}
	id1 := first["occurrence"].(map[string]any)["id"]
	id2 := second["occurrence"].(map[string]any)["id"]
	if id1 != id2 {
		t.Fatalf("replay returned another occurrence: %v vs %v", id1, id2)
	}
}

func TestRunNowRefusesADisabledScheduleAndABadKey(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("停", "b2", "k9"))
	_, e := a.RunNow(context.Background(), s.ID, RunInput{ClientRequestID: "bad key!"})
	wantStatus(t, e, http.StatusBadRequest)
	off := false
	if _, e := a.Patch(context.Background(), s.ID, PatchInput{Enabled: &off}); e != nil {
		t.Fatalf("disable: %v", e.Body)
	}
	_, e = a.RunNow(context.Background(), s.ID, RunInput{})
	wantStatus(t, e, http.StatusConflict)
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM schedule_occurrences WHERE schedule_id = ?", s.ID); n != 0 {
		t.Fatalf("refused run must not create an occurrence, got %d", n)
	}
}

func TestManualKeyMergedIntoOpenOccurrenceReplaysTheSameOccurrenceAfterItFinishes(t *testing.T) {
	a, r, store, _ := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("併", "b2", "k10"))
	occ := seedOccurrence(t, store, s, "occ-open")
	first, e := a.RunNow(context.Background(), s.ID, RunInput{ClientRequestID: "m-1"})
	if e != nil {
		t.Fatalf("merge run: %v", e.Body)
	}
	if got := first["occurrence"].(map[string]any)["id"]; got != occ.ID {
		t.Fatalf("manual run should merge into open occurrence %s, got %v", occ.ID, got)
	}
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		return FinishOpen(context.Background(), q, occ.ID, "done", "ok", db.Now())
	}); err != nil {
		t.Fatal(err)
	}
	again, e := a.RunNow(context.Background(), s.ID, RunInput{ClientRequestID: "m-1"})
	if e != nil {
		t.Fatalf("replay after finish: %v", e.Body)
	}
	if got := again["occurrence"].(map[string]any)["id"]; got != occ.ID {
		t.Fatalf("replay after finish should return %s, got %v", occ.ID, got)
	}
	_ = r
}

func TestManualKeyAbsorbedByScheduledOccurrenceWithNoKeyReplaysThatOccurrence(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("吸", "b2", "k11"))
	occ := seedOccurrence(t, store, s, "occ-plain")
	got, e := a.RunNow(context.Background(), s.ID, RunInput{ClientRequestID: "abs-1"})
	if e != nil || got["occurrence"].(map[string]any)["id"] != occ.ID {
		t.Fatalf("absorbed run: %v %v", e, got)
	}
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		return FinishOpen(context.Background(), q, occ.ID, "done", "ok", db.Now())
	}); err != nil {
		t.Fatal(err)
	}
	again, e := a.RunNow(context.Background(), s.ID, RunInput{ClientRequestID: "abs-1"})
	if e != nil || again["occurrence"].(map[string]any)["id"] != occ.ID {
		t.Fatalf("replay of absorbed key: %v %v", e, again)
	}
}

func TestDryRunHasDistinctSourceKeyAndNeverMergesWithAFormalRun(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("試", "b2", "k12"))
	dry, e := a.RunNow(context.Background(), s.ID, RunInput{ClientRequestID: "same", DryRun: true})
	if e != nil {
		t.Fatalf("dry run: %v", e.Body)
	}
	dryOcc := dry["occurrence"].(map[string]any)
	if dryOcc["source"] != "dry_run" || !strings.HasPrefix(dryOcc["prompt"].(string), dryRunPrefix) {
		t.Fatalf("dry run view: %v", dryOcc)
	}
	_, e = a.RunNow(context.Background(), s.ID, RunInput{ClientRequestID: "same"})
	wantStatus(t, e, http.StatusConflict)
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM schedule_occurrences WHERE schedule_id = ? AND source = 'manual'", s.ID); n != 0 {
		t.Fatalf("formal run must not be created while dry run open, got %d", n)
	}
}

func TestScheduledDueIsNotConsumedOrMergedWhileADryRunIsOpen(t *testing.T) {
	a, r, store, _ := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("試排", "b2", "k13"))
	if _, e := a.RunNow(context.Background(), s.ID, RunInput{DryRun: true}); e != nil {
		t.Fatalf("dry run: %v", e.Body)
	}
	before := getSched(t, store, s.ID).NextDue
	cur := *getSched(t, store, s.ID)
	if err := r.Materialize(context.Background(), cur, "2026-12-03T10:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	after := getSched(t, store, s.ID)
	if *after.NextDue != *before {
		t.Fatalf("next_due moved while dry run open: %s -> %s", *before, *after.NextDue)
	}
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM schedule_occurrences WHERE schedule_id = ? AND source = 'scheduled'", s.ID); n != 0 {
		t.Fatalf("scheduled due must not be consumed, got %d", n)
	}
}

func TestDryRunNeverRetriesAndNeverSendsFailureNotices(t *testing.T) {
	a, r, store, h := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("試失", "b2", "k14"))
	dry, e := a.RunNow(context.Background(), s.ID, RunInput{DryRun: true})
	if e != nil {
		t.Fatalf("dry run: %v", e.Body)
	}
	id := dry["occurrence"].(map[string]any)["id"].(string)
	occ := getOcc(t, store, id)
	sched := getSched(t, store, s.ID)
	if RetryAt(sched, occ, "failed", db.Now()) != nil {
		t.Fatal("dry run must never schedule a retry")
	}
	msg := "boom"
	r.notifyTerminal(context.Background(), *sched, id, "failed", &msg, 1, true)
	if len(h.notices) != 0 {
		t.Fatalf("dry run must not send failure notices: %+v", h.notices)
	}
}

func TestBatchRebindIsAtomicWhenAnyScheduleHasAnOpenExecution(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	s1 := mustCreate(t, a, dailyInput("甲", "b2", "k15"))
	s2 := mustCreate(t, a, dailyInput("乙", "b2", "k16"))
	seedOccurrence(t, store, s2, "occ-blocked")
	_, e := a.Rebind(context.Background(), "p1", []string{s1.ID, s2.ID}, "b3")
	wantStatus(t, e, http.StatusConflict)
	if got := getSched(t, store, s1.ID).BotID; got != "b2" {
		t.Fatalf("batch must be atomic: s1 moved to %s", got)
	}
}

func TestBatchRebindRejectsMissingTargetWithoutMutatingSchedules(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	s1 := mustCreate(t, a, dailyInput("甲", "b2", "k17"))
	_, e := a.Rebind(context.Background(), "p1", []string{s1.ID, "no-such-id"}, "b3")
	wantStatus(t, e, http.StatusNotFound)
	if got := getSched(t, store, s1.ID); got.BotID != "b2" || got.Generation != 1 {
		t.Fatalf("missing target must not mutate: %+v", got)
	}
}

func TestRebindingOrChangingTheBotNeedsADedicatedTarget(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	s := mustCreate(t, a, dailyInput("甲", "b2", "k18"))
	_, e := a.Rebind(context.Background(), "p1", []string{s.ID}, "b1")
	wantStatus(t, e, http.StatusBadRequest)
	if got := getSched(t, store, s.ID).BotID; got != "b2" {
		t.Fatalf("refused rebind must not move schedule: %s", got)
	}
}

func TestRebindMovesSchedulesToAnotherDedicatedBot(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	s1 := mustCreate(t, a, dailyInput("甲", "b2", "k19"))
	s2 := mustCreate(t, a, dailyInput("乙", "b2", "k20"))
	if _, e := a.Rebind(context.Background(), "p1", []string{s1.ID, s2.ID}, "b3"); e != nil {
		t.Fatalf("rebind: %v", e.Body)
	}
	for _, id := range []string{s1.ID, s2.ID} {
		if got := getSched(t, store, id); got.BotID != "b3" || got.Generation != 2 {
			t.Fatalf("schedule %s not rebound: %+v", id, got)
		}
	}
}

func strPtr(s string) *string { return &s }

func TestCreateFingerprintMatchesRustBytes(t *testing.T) {
	raw, err := os.ReadFile("testdata/create_fp_rust.tsv")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		in, want, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("bad golden line: %q", line)
		}
		c := DefaultCreateInput()
		if err := json.Unmarshal([]byte(in), &c); err != nil {
			t.Fatalf("decode %s: %v", in, err)
		}
		got, err := createFingerprint(c)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("fingerprint drift for %s\n got %s\nwant %s", in, got, want)
		}
		n++
	}
	if n != 6 {
		t.Fatalf("golden cases = %d", n)
	}
}

func TestCreateWithoutRetryFieldsDefaultsToTwoRetriesOneMinuteAndNoDeadline(t *testing.T) {
	a, _, _, _ := newAPI(t, apiSeed)
	c := DefaultCreateInput()
	body := `{"client_request_id":"crid-d","name":"預設","prompt":"x","bot_id":"b2","tz":"UTC","spec":{"mode":"daily","slots":[{"time":"09:00"},{"time":"18:00"}]}}`
	if err := json.Unmarshal([]byte(body), &c); err != nil {
		t.Fatal(err)
	}
	s, e := a.Create(context.Background(), "p1", c)
	if e != nil {
		t.Fatalf("create: %v", e.Body)
	}
	if s.RetryCount != 2 || s.RetryIntervalMins != 1 || s.RetryDeadlineMins != 10080 {
		t.Fatalf("defaults: %d/%d/%d", s.RetryCount, s.RetryIntervalMins, s.RetryDeadlineMins)
	}
	v, e := a.View(context.Background(), s.ID)
	if e != nil || len(v["spec"].(map[string]any)["slots"].([]any)) != 2 {
		t.Fatalf("two slots must be stored: %v %v", e, v["spec"])
	}
}

func TestAnOldScheduleKeepsItsStoredValuesAndItsOldDeadlineStillApplies(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	s := seedSchedule(t, store, "old")
	v, e := a.View(context.Background(), s.ID)
	if e != nil {
		t.Fatalf("view: %v", e.Body)
	}
	if v["retry_count"] != int64(0) || v["retry_interval_mins"] != int64(3) || v["retry_deadline_mins"] != int64(15) {
		t.Fatalf("stored values changed: %v %v %v", v["retry_count"], v["retry_interval_mins"], v["retry_deadline_mins"])
	}
}

func TestRandomWindowMaterializesOnceAndStoresTheNextDrawOnTheFollowingDay(t *testing.T) {
	_, r, store, _ := newAPI(t, apiSeed)
	now := time.Now().UTC()
	lo, hi := now.Add(-time.Minute), now.Add(time.Minute)
	if lo.Format("2006-01-02") != hi.Format("2006-01-02") {
		t.Skip("window crosses midnight")
	}
	start, end := lo.Format("15:04:05"), hi.Format("15:04:05")
	s := seedSchedule(t, store, "rw")
	spec := `{"mode":"daily","time":"` + start + `","slots":[{"time":"` + start + `","label":"","until":"` + end + `"}]}`
	due := now.Add(-time.Second).Format("2006-01-02T15:04:05.000Z")
	exec(t, store, "UPDATE schedules SET spec_json = ?, next_due = ? WHERE id = ?", spec, due, s.ID)
	s.SpecJSON, s.NextDue = spec, &due
	if err := r.Materialize(context.Background(), *s, db.Now()); err != nil {
		t.Fatal(err)
	}
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM schedule_occurrences WHERE schedule_id = ?", s.ID); n != 1 {
		t.Fatalf("occurrences = %d", n)
	}
	next, err := time.Parse(time.RFC3339Nano, *getSched(t, store, s.ID).NextDue)
	if err != nil {
		t.Fatal(err)
	}
	if !next.After(now.Add(12 * time.Hour)) {
		t.Fatalf("next draw should be on the following day, got %s", next)
	}
}

func TestRandomWindowCreateRejectsBadRangesWithACodeAndStoresTheDraw(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	bad := dailyInput("壞", "b2", "crid-bad")
	bad.Spec.Slots = &[]SlotIn{{Time: "09:00", Until: strPtr("08:00")}}
	_, e := a.Create(context.Background(), "p1", bad)
	wantStatus(t, e, http.StatusBadRequest)
	if e.Body["error"] != "slot_range_not_after_start" {
		t.Fatalf("code = %v", e.Body["error"])
	}
	ok := dailyInput("好", "b2", "crid-range")
	ok.Spec.Slots = &[]SlotIn{{Time: "09:00", Until: strPtr("09:05")}}
	s, e := a.Create(context.Background(), "p1", ok)
	if e != nil {
		t.Fatalf("create: %v", e.Body)
	}
	due, err := time.Parse(time.RFC3339Nano, *s.NextDue)
	if err != nil {
		t.Fatal(err)
	}
	secs := due.UTC().Hour()*3600 + due.UTC().Minute()*60 + due.UTC().Second()
	if secs < 9*3600 || secs > 9*3600+300 {
		t.Fatalf("draw outside window: %s", due)
	}
	v, e := a.View(context.Background(), s.ID)
	if e != nil || *getSched(t, store, s.ID).NextDue != *s.NextDue || v["next_due"].(*string) == nil || *v["next_due"].(*string) != *s.NextDue {
		t.Fatalf("stored draw must be returned unchanged: %v", v["next_due"])
	}
}

func TestReplayingACreateKeyOfADeletedScheduleConflictsAndCreatesNothing(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	first := mustCreate(t, a, dailyInput("早報", "b2", "k-del"))
	if e := a.Delete(context.Background(), first.ID); e != nil {
		t.Fatalf("delete: %v", e.Body)
	}
	_, e := a.Create(context.Background(), "p1", dailyInput("早報", "b2", "k-del"))
	wantStatus(t, e, http.StatusConflict)
	if e.Body["error"] != "schedule_deleted" {
		t.Fatalf("body = %v", e.Body)
	}
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM schedules WHERE create_crid = ?", "k-del"); n != 1 {
		t.Fatalf("replay must not create a row: %d", n)
	}
}
