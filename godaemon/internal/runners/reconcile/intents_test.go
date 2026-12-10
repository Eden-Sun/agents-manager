package reconcile

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeIntents struct {
	mu            sync.Mutex
	rows          map[string]*Intent
	order         []string
	notified      []string
	openFails     int
	recordFails   bool
	ownedFails    bool
	expireCalls   int
	sweepCalls    int
	expireHosts   []string
	claimObserver func(id string)
}

func newIntents() *fakeIntents { return &fakeIntents{rows: map[string]*Intent{}} }

func (f *fakeIntents) add(kind, subject, host, payload string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := fmt.Sprintf("intent-%02d", len(f.order)+1)
	f.rows[id] = &Intent{ID: id, Kind: kind, SubjectID: subject, Host: host, PayloadJSON: payload, Status: "pending"}
	f.order = append(f.order, id)
	return id
}

func (f *fakeIntents) status(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rows[id].Status
}

func (f *fakeIntents) attempts(id string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rows[id].Attempts
}

func (f *fakeIntents) set(id string, fn func(*Intent)) {
	f.mu.Lock()
	fn(f.rows[id])
	f.mu.Unlock()
}

func (f *fakeIntents) ExpireOverdue(_ context.Context, _ string, _ string, known []string) ([]Intent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expireCalls++
	f.expireHosts = append([]string(nil), known...)
	return nil, nil
}

func (f *fakeIntents) SweepFinished(context.Context) error {
	f.mu.Lock()
	f.sweepCalls++
	f.mu.Unlock()
	return nil
}

func (f *fakeIntents) Open(context.Context) ([]Intent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.openFails > 0 {
		f.openFails--
		return nil, errors.New("no such table: intents")
	}
	var out []Intent
	for _, id := range f.order {
		r := f.rows[id]
		if r.Status == "pending" || r.Status == "running" {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (f *fakeIntents) Claim(_ context.Context, id, boot string) (bool, error) {
	f.mu.Lock()
	r, ok := f.rows[id]
	claimed := ok && (r.Status == "pending" || (r.Status == "running" && strOr(r.OwnerBoot) != boot))
	if claimed {
		b := boot
		r.Status, r.OwnerBoot = "running", &b
		r.Attempts++
	}
	obs := f.claimObserver
	f.mu.Unlock()
	if claimed && obs != nil {
		obs(id)
	}
	return claimed, nil
}

func (f *fakeIntents) Get(_ context.Context, id string) (*Intent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.rows[id]
	if !ok {
		return nil, nil
	}
	cp := *r
	return &cp, nil
}

func (f *fakeIntents) RecordFailure(_ context.Context, id, why string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recordFails {
		return false, errors.New("injected")
	}
	r, ok := f.rows[id]
	if !ok {
		return false, nil
	}
	if r.Attempts >= MaxIntentAttempts {
		if r.Status != "pending" && r.Status != "running" {
			return false, nil
		}
		r.Status = "failed"
		f.notified = append(f.notified, id)
		return true, nil
	}
	if r.Status == "running" {
		r.Status = "pending"
	}
	return false, nil
}

func (f *fakeIntents) RecordFailureOnOwned(_ context.Context, id, boot, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ownedFails {
		return false, errors.New("injected")
	}
	r, ok := f.rows[id]
	if !ok || r.Status != "running" || strOr(r.OwnerBoot) != boot {
		return false, nil
	}
	r.Status = "pending"
	return true, nil
}

func (f *fakeIntents) finish(id, status string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.rows[id]; ok && (r.Status == "pending" || r.Status == "running") {
		r.Status = status
	}
	return nil
}

func (f *fakeIntents) Abandon(_ context.Context, id, _ string) error {
	return f.finish(id, "abandoned")
}
func (f *fakeIntents) Complete(_ context.Context, id string) error { return f.finish(id, "done") }

type fakeHold struct {
	mu   sync.Mutex
	held map[string]bool
}

func newHold(ids ...string) *fakeHold {
	h := &fakeHold{held: map[string]bool{}}
	for _, id := range ids {
		h.held[id] = true
	}
	return h
}

func (h *fakeHold) RetainOpen(ids []string) {
	keep := map[string]bool{}
	for _, id := range ids {
		keep[id] = true
	}
	h.mu.Lock()
	for id := range h.held {
		if !keep[id] {
			delete(h.held, id)
		}
	}
	h.mu.Unlock()
}

func (h *fakeHold) ReleaseIntent(id string) {
	h.mu.Lock()
	delete(h.held, id)
	h.mu.Unlock()
}

func (h *fakeHold) holds(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[id]
}

type fakeResume struct {
	e         *env
	mu        sync.Mutex
	fail      map[string]error
	restarts  int
	rotations int
}

func (l *fakeResume) failure(bot string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fail[bot]
}

func (l *fakeResume) ResumeRestartLocked(_ context.Context, botID string, _ ports.StartOpts, fromRun *string) error {
	if err := l.failure(botID); err != nil {
		return err
	}
	l.mu.Lock()
	l.restarts++
	l.mu.Unlock()
	if fromRun != nil {
		l.e.exec("UPDATE runs SET state='exited' WHERE id=? AND state IN ('stopping','stopped')", *fromRun)
	}
	l.e.exec("UPDATE runs SET state='exited' WHERE bot_id=? AND state='stopping'", botID)
	l.e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES (?,?,'running','idle',?)", db.NewULID(), botID, db.Now())
	return nil
}

func (l *fakeResume) ResumeCredentialRotationLocked(_ context.Context, botID string, _ ports.StartOpts, runID string) error {
	if err := l.failure(botID); err != nil {
		return err
	}
	l.mu.Lock()
	l.rotations++
	l.mu.Unlock()
	l.e.exec("UPDATE runs SET state='exited' WHERE id=?", runID)
	l.e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES (?,?,'running','idle',?)", db.NewULID(), botID, db.Now())
	return nil
}

type staticHosts []string

func (s staticHosts) Names(context.Context) []string { return s }

type intentEnv struct {
	*env
	r       *IntentRecovery
	intents *fakeIntents
	hold    *fakeHold
	lc      *fakeResume
	locks   *appstate.BotLocks
}

func newIntentEnv(t *testing.T) *intentEnv {
	t.Helper()
	e := newEnv(t)
	ie := &intentEnv{env: e, intents: newIntents(), hold: newHold(), lc: &fakeResume{e: e, fail: map[string]error{}}, locks: appstate.NewBotLocks()}
	ie.r = ie.recovery("boot-2", ie.hold)
	return ie
}

func (ie *intentEnv) recovery(boot string, hold RestartHold) *IntentRecovery {
	ie.t.Helper()
	r, err := NewIntentRecovery(IntentDeps{Store: ie.store, Intents: ie.intents, Hold: hold, Lifecycle: ie.lc, Locks: ie.locks, Hosts: staticHosts{"local"}, BootID: boot})
	if err != nil {
		ie.t.Fatal(err)
	}
	r.delay = func(int) time.Duration { return 5 * time.Millisecond }
	ie.t.Cleanup(r.Close)
	return r
}

func (ie *intentEnv) runs(bot string) int64 {
	return ie.scalar("SELECT COUNT(*) FROM runs WHERE bot_id=?", bot).(int64)
}

func (ie *intentEnv) runState(run string) string {
	return ie.scalar("SELECT state FROM runs WHERE id=?", run).(string)
}

func (ie *intentEnv) waitStatus(id, want string) {
	ie.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for ie.intents.status(id) != want {
		if time.Now().After(deadline) {
			ie.t.Fatalf("intent %s stayed %s, want %s", id, ie.intents.status(id), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (ie *intentEnv) runningBot(name string) (string, string) {
	b := ie.bot(name, "claude", "p-local")
	return b, ie.run(b, "running", "idle")
}

func (ie *intentEnv) diedAfterStop(name string) (string, string, string) {
	b, r := ie.runningBot(name)
	ie.exec("UPDATE runs SET state='stopped' WHERE id=?", r)
	id := ie.intents.add("restart", b, "local", fmt.Sprintf(`{"opts":{},"from_run_id":%q}`, r))
	ie.intents.set(id, func(i *Intent) { old := "boot-1"; i.OwnerBoot = &old })
	return b, r, id
}

func refusesAnUndecodableIntent(t *testing.T, payload func(run string) string, why string) {
	ie := newIntentEnv(t)
	bot, run := ie.runningBot("undecodable")
	id := ie.intents.add("restart", bot, "local", payload(run))
	out := ie.r.DriveOnce(context.Background(), id)
	if !out.Retry() {
		t.Fatalf("%s: %v", why, out)
	}
	if ie.runState(run) != "running" || ie.runs(bot) != 1 || ie.intents.status(id) != "pending" {
		t.Fatalf("%s: world changed", why)
	}
}

func TestRecoveryRefusesAnIntentWhoseOptionsAreMissing(t *testing.T) {
	refusesAnUndecodableIntent(t, func(run string) string { return fmt.Sprintf(`{"from_run_id":%q}`, run) }, "opts missing")
}

func TestRecoveryRefusesAnOptionWithTheWrongType(t *testing.T) {
	refusesAnUndecodableIntent(t, func(run string) string {
		return fmt.Sprintf(`{"opts":{"resume_required":"true"},"from_run_id":%q}`, run)
	}, "opts typed")
}

func TestRecoveryRefusesAMalformedSourceRun(t *testing.T) {
	refusesAnUndecodableIntent(t, func(string) string { return `{"opts":{},"from_run_id":7}` }, "from_run_id typed")
}

func TestRecoveryRefusesAnUnknownSchemaVersion(t *testing.T) {
	refusesAnUndecodableIntent(t, func(run string) string { return fmt.Sprintf(`{"schema":99,"opts":{},"from_run_id":%q}`, run) }, "schema")
}

func TestDecodePayloadFollowsTheRustRules(t *testing.T) {
	t.Parallel()
	ok := []struct {
		raw  string
		want decodedPayload
	}{
		{`{"opts":{},"from_run_id":null}`, decodedPayload{}},
		{`{"schema":1,"opts":{"resume_native":true,"unknown":1},"from_run_id":"r1","credential_rotation":true}`, decodedPayload{opts: ports.StartOpts{ResumeNative: true}, fromRun: ptr("r1"), credentialRotation: true}},
		{`{"opts":{"fork_session":null,"require_idle":true},"from_run_id":"r2"}`, decodedPayload{opts: ports.StartOpts{RequireIdle: true}, fromRun: ptr("r2")}},
	}
	for _, c := range ok {
		got, err := decodePayload(c.raw)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v %v", c.raw, got, err)
		}
	}
	bad := map[string]string{
		`not json`:                        "缺少 opts",
		`[1]`:                             "缺少 opts",
		`null`:                            "缺少 opts",
		`{"opts":{}}`:                     "from_run_id",
		`{"opts":"x","from_run_id":null}`: "opts 解不開",
		`{"opts":{"resume_native":null},"from_run_id":null}`:     "opts 解不開",
		`{"opts":{},"from_run_id":null,"credential_rotation":1}`: "credential_rotation",
		`{"schema":"1","opts":{},"from_run_id":null}`:            `未知的內容版本 "1"`,
		`{"schema":1.0,"opts":{},"from_run_id":null}`:            "未知的內容版本",
	}
	for raw, want := range bad {
		if _, err := decodePayload(raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", raw, err, want)
		}
	}
}

func ptr(s string) *string { return &s }

func TestARestartKilledBetweenStopAndStartIsCompletedOnBootExactlyOnce(t *testing.T) {
	ie := newIntentEnv(t)
	bot, run1, id := ie.diedAfterStop("victim")
	ctx := context.Background()
	ie.r.RecoverHost(ctx, "local")
	run2 := ie.activeRunID(bot)
	if run2 == "" || run2 == run1 {
		t.Fatal("the bot must come back")
	}
	if ie.runState(run1) != "exited" || ie.intents.status(id) != "done" {
		t.Fatalf("%s %s", ie.runState(run1), ie.intents.status(id))
	}
	ie.r.RecoverHost(ctx, "local")
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); ie.r.RecoverHost(ctx, "local") }()
	}
	wg.Wait()
	if ie.runs(bot) != 2 {
		t.Fatal(ie.runs(bot))
	}
	if ie.intents.expireCalls == 0 || ie.intents.sweepCalls == 0 || !reflect.DeepEqual(ie.intents.expireHosts, []string{"local"}) {
		t.Fatal("expire and sweep run before recovery")
	}
}

func TestAFinishedRecoveryReleasesTheBootHold(t *testing.T) {
	ie := newIntentEnv(t)
	bot, _, id := ie.diedAfterStop("queued-victim")
	ie.hold.held[id] = true
	ie.hold.held["closed-intent"] = true
	ie.r.RecoverHost(context.Background(), "local")
	if ie.activeRunID(bot) == "" || ie.hold.holds(id) {
		t.Fatal("hold released after the intent finished")
	}
	if ie.hold.holds("closed-intent") {
		t.Fatal("retain_open drops holds whose intent is no longer open")
	}
}

func TestConcurrentRecoveryKeepsTheAdoptedHoldUntilTheRestartFinishes(t *testing.T) {
	ie := newIntentEnv(t)
	bot, _, id := ie.diedAfterStop("concurrent-recovery")
	ie.hold.held[id] = true
	guard, err := ie.locks.LockBot(context.Background(), bot)
	if err != nil {
		t.Fatal(err)
	}
	claimed := make(chan struct{})
	ie.intents.claimObserver = func(string) { close(claimed) }
	firstDone := make(chan struct{})
	go func() { ie.r.RecoverHost(context.Background(), "local"); close(firstDone) }()
	<-claimed
	ie.r.RecoverHost(context.Background(), "local")
	holdAfterSecond := ie.hold.holds(id)
	guard.Unlock()
	<-firstDone
	if !holdAfterSecond {
		t.Fatal("the second recovery must not release the first one's hold")
	}
	if ie.activeRunID(bot) == "" || ie.hold.holds(id) || ie.intents.status(id) != "done" {
		t.Fatal("the first recovery completes and then releases")
	}
}

func TestAnotherRecoveryInstanceNeverReleasesOurBootHolds(t *testing.T) {
	ie := newIntentEnv(t)
	_, _, id := ie.diedAfterStop("held")
	ie.hold.held[id] = true
	otherHold := newHold()
	other := &intentEnv{env: ie.env, intents: newIntents(), hold: otherHold, lc: ie.lc, locks: appstate.NewBotLocks()}
	otherR, err := NewIntentRecovery(IntentDeps{Store: ie.store, Intents: other.intents, Hold: otherHold, Lifecycle: ie.lc, Locks: other.locks, Hosts: staticHosts{"local"}, BootID: "boot-x"})
	if err != nil {
		t.Fatal(err)
	}
	defer otherR.Close()
	otherR.RecoverHost(context.Background(), "local")
	if !ie.hold.holds(id) {
		t.Fatal("another recovery must not release our hold")
	}
	ie.r.RecoverHost(context.Background(), "local")
	if ie.hold.holds(id) {
		t.Fatal("our recovery releases it")
	}
}

func TestARestartKilledBeforeAnythingWasStoppedIsAbandoned(t *testing.T) {
	ie := newIntentEnv(t)
	bot, run1 := ie.runningBot("untouched")
	id := ie.intents.add("restart", bot, "local", fmt.Sprintf(`{"opts":{},"from_run_id":%q}`, run1))
	ie.r.RecoverHost(context.Background(), "local")
	if ie.intents.status(id) != "abandoned" || ie.runState(run1) != "running" || ie.runs(bot) != 1 {
		t.Fatal(ie.intents.status(id))
	}
}

func TestARestartKilledInTheMiddleOfTheStopFinishesTheStopAndStarts(t *testing.T) {
	ie := newIntentEnv(t)
	bot, run1 := ie.runningBot("half-stopped")
	ie.exec("UPDATE runs SET state='stopping' WHERE id=?", run1)
	id := ie.intents.add("restart", bot, "local", fmt.Sprintf(`{"opts":{},"from_run_id":%q}`, run1))
	ie.r.RecoverHost(context.Background(), "local")
	run2 := ie.activeRunID(bot)
	if run2 == "" || run2 == run1 || ie.runState(run1) != "exited" || ie.intents.status(id) != "done" {
		t.Fatal(ie.intents.status(id))
	}
}

func TestACompletionThatKeepsFailingGivesUpAfterAFewTriesAndTellsAGM(t *testing.T) {
	ie := newIntentEnv(t)
	bot, _, id := ie.diedAfterStop("doomed")
	ie.lc.fail[bot] = &ports.LcError{Kind: ports.LcBad, Message: "identity is not known"}
	ie.r.RecoverHost(context.Background(), "local")
	ie.waitStatus(id, "failed")
	if ie.intents.attempts(id) != MaxIntentAttempts || !reflect.DeepEqual(ie.intents.notified, []string{id}) {
		t.Fatalf("%d %v", ie.intents.attempts(id), ie.intents.notified)
	}
}

func TestAFailureThatCannotBeRecordedIsStillRetriedAndEventuallyGivesUp(t *testing.T) {
	ie := newIntentEnv(t)
	bot, _, id := ie.diedAfterStop("unrecordable")
	ie.hold.held[id] = true
	ie.lc.fail[bot] = &ports.LcError{Kind: ports.LcBad, Message: "identity ghost"}
	ie.intents.recordFails, ie.intents.ownedFails = true, true
	ctx := context.Background()
	if out := ie.r.DriveOnce(ctx, id); !out.Retry() || !strings.Contains(out.Why, "補記也失敗") {
		t.Fatalf("%v %q", out, out.Why)
	}
	if ie.intents.status(id) != "running" {
		t.Fatal(ie.intents.status(id))
	}
	if out := ie.r.DriveOnce(ctx, id); !out.Retry() {
		t.Fatalf("must not be treated as in progress: %v", out)
	}
	ie.intents.mu.Lock()
	ie.intents.recordFails, ie.intents.ownedFails = false, false
	ie.intents.mu.Unlock()
	ie.lc.mu.Lock()
	delete(ie.lc.fail, bot)
	ie.lc.mu.Unlock()
	if out := ie.r.DriveOnce(ctx, id); !out.Finished() {
		t.Fatal(out)
	}
	if ie.intents.status(id) != "done" || ie.activeRunID(bot) == "" {
		t.Fatal("recovered")
	}
}

func TestARecordFailureErrorFallsBackToTheOwnedPendingFlip(t *testing.T) {
	ie := newIntentEnv(t)
	bot, _, id := ie.diedAfterStop("owned-flip")
	ie.lc.fail[bot] = errInjected
	ie.intents.recordFails = true
	out := ie.r.DriveOnce(context.Background(), id)
	if !out.Retry() || !strings.Contains(out.Why, "已補記為 pending") || ie.intents.status(id) != "pending" {
		t.Fatalf("%v %q %s", out, out.Why, ie.intents.status(id))
	}
	if out := ie.r.DriveOnce(context.Background(), id); !out.Retry() {
		t.Fatal(out)
	}
}

func TestASecondCallerSeesInProgressWhileTheFirstIsDriving(t *testing.T) {
	ie := newIntentEnv(t)
	id := "test-driving-" + db.NewULID()
	if !ie.r.enter(id) {
		t.Fatal("first caller registers")
	}
	if ie.r.enter(id) {
		t.Fatal("second caller refused")
	}
	if out := ie.r.DriveOnce(context.Background(), id); !out.InProgress() {
		t.Fatal(out)
	}
	ie.r.leave(id)
	if !ie.r.enter(id) {
		t.Fatal("released on leave")
	}
	ie.r.leave(id)
}

func (ie *intentEnv) rotationIntent(bot, run string) string {
	return ie.intents.add("restart", bot, "local", fmt.Sprintf(`{"credential_rotation":true,"opts":{},"from_run_id":%q,"bot_name":"x"}`, run))
}

func TestACredentialRotationIntentRestartsTheOldLiveRunOnceOnBoot(t *testing.T) {
	ie := newIntentEnv(t)
	bot, run1 := ie.runningBot("rotation-recovery")
	id := ie.rotationIntent(bot, run1)
	ctx := context.Background()
	ie.r.RecoverHost(ctx, "local")
	run2 := ie.activeRunID(bot)
	if run2 == "" || run2 == run1 || ie.intents.status(id) != "done" || ie.lc.rotations != 1 {
		t.Fatal("the pane with the revoked credential must be replaced")
	}
	ie.r.RecoverHost(ctx, "local")
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); ie.r.RecoverHost(ctx, "local") }()
	}
	wg.Wait()
	if ie.runs(bot) != 2 {
		t.Fatal(ie.runs(bot))
	}
}

func TestACredentialRotationRetryDoesNotReviveARunStoppedByTheUser(t *testing.T) {
	ie := newIntentEnv(t)
	bot, run1 := ie.runningBot("rotation-user-stop")
	id := ie.rotationIntent(bot, run1)
	ie.exec("UPDATE runs SET state='stopped' WHERE id=?", run1)
	if out := ie.r.DriveOnce(context.Background(), id); !out.Finished() {
		t.Fatal(out)
	}
	if ie.runs(bot) != 1 || ie.runState(run1) != "stopped" || ie.activeRunID(bot) != "" || ie.intents.status(id) != "done" {
		t.Fatal("the user stop must be respected")
	}
}

func TestARestartRetryDoesNotReviveABotTheUserStartedAndStoppedMeanwhile(t *testing.T) {
	ie := newIntentEnv(t)
	bot, _, id := ie.diedAfterStop("restart-user-stop")
	run2 := ie.run(bot, "running", "idle")
	ie.exec("UPDATE runs SET state='stopped' WHERE id=?", run2)
	if out := ie.r.DriveOnce(context.Background(), id); !out.Finished() {
		t.Fatal(out)
	}
	if ie.runs(bot) != 2 || ie.activeRunID(bot) != "" || ie.intents.status(id) != "done" || ie.lc.restarts != 0 {
		t.Fatal("the retry must not start a third run")
	}
}

func TestARestartWithoutASourceRunIsRecovered(t *testing.T) {
	ie := newIntentEnv(t)
	bot, run1 := ie.runningBot("restart-stale-merge")
	ie.exec("UPDATE runs SET state='stopped' WHERE id=?", run1)
	id := ie.intents.add("restart", bot, "local", `{"opts":{},"from_run_id":null}`)
	ie.r.RecoverHost(context.Background(), "local")
	if ie.activeRunID(bot) == "" || ie.intents.status(id) != "done" || ie.runs(bot) != 2 {
		t.Fatal("an explicit restart without a source run must be recovered")
	}
}

func TestAnUnreadableIntentListRemainsDiscoveryDebtUntilTheDatabaseRecovers(t *testing.T) {
	ie := newIntentEnv(t)
	bot, run1 := ie.runningBot("rotation-discovery-retry")
	id := ie.rotationIntent(bot, run1)
	ie.intents.openFails = 7
	ie.r.RecoverHost(context.Background(), "local")
	ie.waitStatus(id, "done")
	if run2 := ie.activeRunID(bot); run2 == "" || run2 == run1 || ie.runs(bot) != 2 {
		t.Fatal("the stale run must be replaced once")
	}
}

func TestResumeHandlesTheRemainingWorlds(t *testing.T) {
	ie := newIntentEnv(t)
	ctx := context.Background()
	gone, goneRun := ie.runningBot("gone")
	goneID := ie.intents.add("restart", gone, "local", fmt.Sprintf(`{"opts":{},"from_run_id":%q}`, goneRun))
	ie.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), gone)
	if out := ie.r.DriveOnce(ctx, goneID); !out.Finished() || ie.intents.status(goneID) != "abandoned" {
		t.Fatal("a deleted bot abandons the intent")
	}
	back, oldRun := ie.runningBot("already-back")
	ie.exec("UPDATE runs SET state='exited' WHERE id=?", oldRun)
	ie.run(back, "running", "idle")
	backID := ie.intents.add("restart", back, "local", fmt.Sprintf(`{"opts":{},"from_run_id":%q}`, oldRun))
	if out := ie.r.DriveOnce(ctx, backID); !out.Finished() || ie.intents.status(backID) != "done" || ie.lc.restarts != 0 {
		t.Fatal("a different active run completes the intent")
	}
	unc, _, uncID := ie.diedAfterStop("uncommitted")
	ie.lc.fail[unc] = ports.NewLcUncommitted("start_state_uncommitted", "r", "m", "d")
	if out := ie.r.DriveOnce(ctx, uncID); !out.Finished() || ie.intents.status(uncID) != "done" {
		t.Fatal("an uncommitted record without a start error still completes")
	}
	bad, _, badID := ie.diedAfterStop("start-error")
	ie.lc.fail[bad] = &ports.LcError{Kind: ports.LcUncommitted, Body: map[string]any{"start_error": "boom"}}
	if out := ie.r.DriveOnce(ctx, badID); !out.Retry() || ie.intents.status(badID) != "pending" {
		t.Fatal("a start error is a retry")
	}
	other := ie.intents.add("restart", "missing", "local", `{}`)
	ie.intents.set(other, func(i *Intent) { i.Status = "done" })
	if out := ie.r.DriveOnce(ctx, other); !out.Finished() {
		t.Fatal("a finished intent is finished")
	}
}

func TestOtherHostsAndKindsAreNotDriven(t *testing.T) {
	ie := newIntentEnv(t)
	bot, _, _ := ie.diedAfterStop("elsewhere")
	ie.intents.set("intent-01", func(i *Intent) { i.Host = "far" })
	del := ie.intents.add("delete", bot, "local", `{}`)
	ie.r.RecoverHost(context.Background(), "local")
	if ie.intents.status("intent-01") != "pending" || ie.intents.status(del) != "pending" || ie.activeRunID(bot) != "" {
		t.Fatal("only restart intents of this host are driven")
	}
}

func TestRetryLoopGivesUpTheHoldAfterTooManyInProgressRounds(t *testing.T) {
	ie := newIntentEnv(t)
	id := "stuck-" + db.NewULID()
	ie.hold.held[id] = true
	ie.r.enter(id)
	ie.r.retryLoop(context.Background(), id)
	ie.r.leave(id)
	if ie.hold.holds(id) {
		t.Fatal("the hold is released after MAX in-progress rounds")
	}
}

func TestRecoveryRetryDelayMatchesRust(t *testing.T) {
	t.Parallel()
	want := []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second, 60 * time.Second}
	for i, w := range want {
		if got := RecoveryRetryDelay(i); got != w {
			t.Errorf("%d: %v", i, got)
		}
	}
	if RecoveryRetryDelay(-1) != 2*time.Second {
		t.Error("negative attempt")
	}
}

func TestAZeroOrIncompleteIntentRecoveryFailsClosed(t *testing.T) {
	t.Parallel()
	var z *IntentRecovery
	z.RecoverHost(context.Background(), "local")
	z.RetryLater("x")
	z.Close()
	if out := z.DriveOnce(context.Background(), "x"); out.Finished() {
		t.Fatal("zero recovery must not finish intents")
	}
	if _, err := NewIntentRecovery(IntentDeps{}); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	var o Outcome
	if o.Finished() || o.InProgress() || o.Retry() {
		t.Fatal("zero outcome means nothing")
	}
}

func TestCloseJoinsTheBackgroundRetries(t *testing.T) {
	ie := newIntentEnv(t)
	ie.r.delay = func(int) time.Duration { return time.Hour }
	ie.intents.openFails = 1 << 30
	ie.r.RecoverHost(context.Background(), "local")
	ie.r.RetryLater("x")
	done := make(chan struct{})
	go func() { ie.r.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close must cancel and join the retry loops")
	}
	ie.r.RetryLater("y")
}

func TestResumeRereadsTheIntentUnderTheBotLockAndStopsWhenThisBootNoLongerOwnsIt(t *testing.T) {
	for name, steal := range map[string]func(*Intent){
		"another boot": func(i *Intent) { other := "boot-3"; i.OwnerBoot = &other },
		"done":         func(i *Intent) { i.Status = "done" },
		"pending":      func(i *Intent) { i.Status = "pending" },
	} {
		t.Run(name, func(t *testing.T) { resumeRereads(t, steal) })
	}
}

func resumeRereads(t *testing.T, steal func(*Intent)) {
	ie := newIntentEnv(t)
	bot, run1, id := ie.diedAfterStop("victim")
	guard, err := ie.locks.LockBot(context.Background(), bot)
	if err != nil {
		t.Fatal(err)
	}
	claimed := make(chan struct{})
	ie.intents.claimObserver = func(string) { close(claimed) }
	out := make(chan Outcome, 1)
	go func() { out <- ie.r.DriveOnce(context.Background(), id) }()
	<-claimed
	time.Sleep(20 * time.Millisecond)
	ie.intents.set(id, steal)
	guard.Unlock()
	if o := <-out; !o.Finished() {
		t.Fatal(o)
	}
	if ie.activeRunID(bot) != "" || ie.runs(bot) != 1 || ie.runState(run1) != "stopped" {
		t.Fatalf("拿到鎖之後重讀：已不屬於這次開機的 intent 不能再拉起 bot %q %d %s", ie.activeRunID(bot), ie.runs(bot), ie.runState(run1))
	}
}
