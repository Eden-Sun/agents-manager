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
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

type fakeDeleteWorld struct {
	e           *env
	mu          sync.Mutex
	cfgBots     map[string]bool
	cfgProjects map[string]bool
	softErr     map[string]error
	stopErr     map[string]error
	shareErr    map[string]error
	retention   int
	drafts      [][]string
	botShares   []string
	projShares  []string
	stopped     []string
	softDeleted []string
	purged      []string
}

func newDeleteWorld(e *env) *fakeDeleteWorld {
	return &fakeDeleteWorld{e: e, cfgBots: map[string]bool{}, cfgProjects: map[string]bool{}, softErr: map[string]error{}, stopErr: map[string]error{}, shareErr: map[string]error{}}
}

func (w *fakeDeleteWorld) ConfigHasBot(_ context.Context, id string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cfgBots[id]
}

func (w *fakeDeleteWorld) ConfigHasProject(_ context.Context, id string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cfgProjects[id]
}

func (w *fakeDeleteWorld) ScheduleRetentionAfterDelete() {
	w.mu.Lock()
	w.retention++
	w.mu.Unlock()
}

func (w *fakeDeleteWorld) ClearDrafts(_ context.Context, keys []string) {
	w.mu.Lock()
	w.drafts = append(w.drafts, append([]string(nil), keys...))
	w.mu.Unlock()
}

func (w *fakeDeleteWorld) RevokeBotShare(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.shareErr[id]; err != nil {
		return err
	}
	w.botShares = append(w.botShares, id)
	return nil
}

func (w *fakeDeleteWorld) RevokeProjectShares(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.shareErr[id]; err != nil {
		return err
	}
	w.projShares = append(w.projShares, id)
	return nil
}

func (w *fakeDeleteWorld) StopForDeleteLocked(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = append(w.stopped, id)
	return w.stopErr[id]
}

func (w *fakeDeleteWorld) SoftDeleteChild(_ context.Context, id string) error {
	w.mu.Lock()
	err := w.softErr[id]
	if err == nil {
		w.softDeleted = append(w.softDeleted, id)
	}
	w.mu.Unlock()
	if err != nil {
		return err
	}
	w.e.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), id)
	return nil
}

func (w *fakeDeleteWorld) PurgeBotDir(_ context.Context, id, host string) {
	w.mu.Lock()
	w.purged = append(w.purged, id+"@"+host)
	w.mu.Unlock()
}

type fakeBeginner struct {
	f   *fakeIntents
	err error
}

func (b fakeBeginner) InsertClaimed(_ context.Context, kind, subject, host string, _ any, _ int64, boot string) (string, bool, error) {
	if b.err != nil {
		return "", false, b.err
	}
	id := b.f.add(kind, subject, host, `{"bots":[]}`)
	b.f.set(id, func(i *Intent) { i.Status, i.OwnerBoot, i.Attempts = "running", &boot, 1 })
	return id, true, nil
}

type deleteEnv struct {
	*env
	rec     *DeleteRecovery
	intents *fakeIntents
	world   *fakeDeleteWorld
	events  *recorder
	locks   *appstate.BotLocks
}

func newDeleteEnv(t *testing.T) *deleteEnv {
	t.Helper()
	e := newEnv(t)
	de := &deleteEnv{env: e, intents: newIntents(), world: newDeleteWorld(e), events: newRecorder(), locks: appstate.NewBotLocks()}
	rec, err := NewDeleteRecovery(DeleteDeps{Store: e.store, Intents: de.intents, Begin: fakeBeginner{f: de.intents}, World: de.world, Locks: de.locks, Events: de.events, BootID: "boot-2"})
	if err != nil {
		t.Fatal(err)
	}
	rec.delay = func(int) time.Duration { return 5 * time.Millisecond }
	t.Cleanup(rec.Close)
	de.rec = rec
	return de
}

func (de *deleteEnv) parentAndChild() (string, string) {
	parent := de.bot("alfa", "claude", "p-local")
	de.world.cfgBots[parent] = true
	de.world.cfgProjects["p-local"] = true
	kid := de.bot("alfa-kid", "claude", "p-local")
	de.exec("UPDATE bots SET managed_by='child', parent_bot_id=? WHERE id=?", parent, kid)
	return parent, kid
}

func (de *deleteEnv) deleted(id string) bool {
	return de.scalar("SELECT COUNT(*) FROM bots WHERE id=? AND deleted_at IS NOT NULL", id) == int64(1)
}

func (de *deleteEnv) decideBot(parent string) {
	de.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), parent)
	de.world.mu.Lock()
	delete(de.world.cfgBots, parent)
	de.world.mu.Unlock()
}

func (de *deleteEnv) decideProject() {
	de.exec("UPDATE projects SET deleted_at=? WHERE id='p-local'", db.Now())
	de.exec("UPDATE bots SET deleted_at=? WHERE project_id='p-local' AND managed_by='user'", db.Now())
	de.world.mu.Lock()
	delete(de.world.cfgProjects, "p-local")
	de.world.mu.Unlock()
}

func (de *deleteEnv) interrupted(kind, subject, payload string) string {
	id := de.intents.add(kind, subject, "local", payload)
	old := "boot-1"
	de.intents.set(id, func(i *Intent) { i.Status, i.OwnerBoot, i.Attempts = "running", &old, 1 })
	return id
}

func botSnapshot(pairs ...string) string {
	var items []string
	for i := 0; i+1 < len(pairs); i += 2 {
		items = append(items, fmt.Sprintf(`{"id":%q,"managed_by":%q}`, pairs[i], pairs[i+1]))
	}
	return `{"bots":[` + strings.Join(items, ",") + `],"requested_by":"test"}`
}

func TestADeleteBotKilledAfterTheDecisionIsCompletedOnBoot(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	de.decideBot(parent)
	id := de.interrupted("delete_bot", parent, botSnapshot(kid, "child"))
	ctx := context.Background()
	de.rec.RecoverHost(ctx, "local")
	if !de.deleted(kid) || de.intents.status(id) != "done" {
		t.Fatal("開機補完：child 收掉了")
	}
	de.rec.RecoverHost(ctx, "local")
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); de.rec.RecoverHost(ctx, "local") }()
	}
	wg.Wait()
	w := de.world
	if de.intents.status(id) != "done" || !reflect.DeepEqual(w.softDeleted, []string{kid}) || w.retention != 1 {
		t.Fatalf("冪等：%v retention=%d", w.softDeleted, w.retention)
	}
	if !reflect.DeepEqual(w.stopped, []string{kid, parent}) || !reflect.DeepEqual(w.purged, []string{kid + "@local", parent + "@local"}) {
		t.Fatalf("stop/purge order: %v %v", w.stopped, w.purged)
	}
	if !reflect.DeepEqual(w.botShares, []string{parent, kid}) {
		t.Fatalf("shares revoked: %v", w.botShares)
	}
	var changed []string
	for _, ev := range de.events.snapshot() {
		if ev.kind == "bot_changed" {
			changed = append(changed, ev.data["bot_id"].(string))
		}
	}
	if !reflect.DeepEqual(changed, []string{kid, parent}) {
		t.Fatalf("events: %v", changed)
	}
}

func TestADeleteBotKilledBeforeTheDecisionIsAbandoned(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	id := de.interrupted("delete_bot", parent, botSnapshot(kid, "child"))
	de.rec.RecoverHost(context.Background(), "local")
	if de.intents.status(id) != "abandoned" || de.deleted(parent) || de.deleted(kid) || de.world.retention != 0 || len(de.world.stopped) != 0 {
		t.Fatal("什麼都沒刪")
	}
}

func TestAUserBotGoneFromConfigButNotYetProjectedIsRetriedNotAbandoned(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	delete(de.world.cfgBots, parent)
	id := de.interrupted("delete_bot", parent, botSnapshot(kid, "child"))
	out := de.rec.DriveOnce(context.Background(), id)
	if !out.Retry() || !strings.Contains(out.Why, "soft delete is not projected yet") || de.intents.status(id) != "pending" || de.deleted(kid) {
		t.Fatalf("%v", out)
	}
	child := de.interrupted("delete_bot", kid, botSnapshot())
	if out := de.rec.DriveOnce(context.Background(), child); !out.Finished() || de.intents.status(child) != "abandoned" || de.world.retention != 0 {
		t.Fatalf("a live child is never in config: abandoned, no retention scan: %v", out)
	}
}

func TestADeleteProjectKilledAfterTheDecisionIsCompletedOnBoot(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	de.decideProject()
	id := de.interrupted("delete_project", "p-local", botSnapshot(parent, "user", kid, "child"))
	de.rec.RecoverHost(context.Background(), "local")
	w := de.world
	if !de.deleted(kid) || de.intents.status(id) != "done" || w.retention != 1 || !reflect.DeepEqual(w.projShares, []string{"p-local"}) {
		t.Fatal("開機補完")
	}
	if !reflect.DeepEqual(w.purged, []string{parent + "@local", kid + "@local"}) || len(w.stopped) != 0 {
		t.Fatalf("project recovery purges every snapshot bot and stops none: %v %v", w.purged, w.stopped)
	}
	if !reflect.DeepEqual(w.drafts, [][]string{{"group:p-local", "bot:" + parent, "bot:" + kid}}) {
		t.Fatalf("專案與它的 bot 草稿都清掉：%v", w.drafts)
	}
	if _, ok := de.events.find(func(ev event) bool { return ev.kind == "project_changed" && ev.data["project_id"] == "p-local" }); !ok {
		t.Fatal("project_changed is emitted")
	}
}

func TestADeleteKilledAfterTheDecisionAlsoClearsTheDraftsOnBoot(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	de.decideBot(parent)
	de.interrupted("delete_bot", parent, botSnapshot(kid, "child"))
	de.rec.RecoverHost(context.Background(), "local")
	if !reflect.DeepEqual(de.world.drafts, [][]string{{"bot:" + parent, "bot:" + kid}}) {
		t.Fatalf("母 bot 與 child 的草稿清掉；專案的草稿不屬於這次刪除：%v", de.world.drafts)
	}
}

func TestADeleteProjectKilledBeforeTheDecisionIsAbandoned(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	id := de.interrupted("delete_project", "p-local", botSnapshot(parent, "user", kid, "child"))
	de.rec.RecoverHost(context.Background(), "local")
	if de.intents.status(id) != "abandoned" || de.deleted(kid) || de.world.retention != 0 {
		t.Fatal("nothing was decided")
	}
	delete(de.world.cfgProjects, "p-local")
	id2 := de.interrupted("delete_project", "p-local", botSnapshot(parent, "user", kid, "child"))
	out := de.rec.DriveOnce(context.Background(), id2)
	if !out.Retry() || !strings.Contains(out.Why, "the project is gone from config.toml but its soft delete is not projected yet") || de.deleted(kid) {
		t.Fatalf("%v", out)
	}
}

func TestAProjectRecoveryWaitsForAUserBotThatIsNotSoftDeletedYet(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	de.exec("UPDATE projects SET deleted_at=? WHERE id='p-local'", db.Now())
	delete(de.world.cfgProjects, "p-local")
	id := de.interrupted("delete_project", "p-local", botSnapshot(kid, "child", parent, "user"))
	out := de.rec.DriveOnce(context.Background(), id)
	if !out.Retry() || out.Why != "user bot "+parent+" is not soft-deleted yet (projection pending)" || !de.deleted(kid) {
		t.Fatalf("%v", out)
	}
	de.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), parent)
	if out := de.rec.DriveOnce(context.Background(), id); !out.Finished() || de.intents.status(id) != "done" {
		t.Fatalf("%v", out)
	}
}

func TestADeleteThatCanNeverBeCompletedGivesUpAndTellsAGM(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	de.decideBot(parent)
	de.world.softErr[kid] = errors.New("boom")
	id := de.interrupted("delete_bot", parent, botSnapshot(kid, "child"))
	de.rec.RecoverHost(context.Background(), "local")
	eventually(t, "the intent fails after MAX_ATTEMPTS", func() bool { return de.intents.status(id) == "failed" })
	de.intents.mu.Lock()
	notified := append([]string(nil), de.intents.notified...)
	de.intents.mu.Unlock()
	if !reflect.DeepEqual(notified, []string{id}) || de.intents.attempts(id) != MaxIntentAttempts || de.deleted(kid) {
		t.Fatalf("AGM inbox 有一則 intent_failed：%v", notified)
	}
}

func TestADeleteWhoseFailureCannotBeRecordedIsStillRetriedByTheSameBoot(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	de.decideBot(parent)
	de.world.softErr[kid] = errors.New("boom")
	de.intents.recordFails, de.intents.ownedFails = true, true
	id := de.interrupted("delete_bot", parent, botSnapshot(kid, "child"))
	ctx := context.Background()
	out := de.rec.DriveOnce(ctx, id)
	if !out.Retry() || de.intents.status(id) != "running" || !strings.Contains(out.Why, "cannot soft-delete child "+kid+": boom（且記不下失敗：injected；改寫回 pending 也失敗：injected）") {
		t.Fatalf("%v", out)
	}
	if out := de.rec.DriveOnce(ctx, id); !out.Retry() {
		t.Fatal("同一顆 boot 的下一輪要續做，不是 Finished")
	}
	de.intents.ownedFails = false
	if out := de.rec.DriveOnce(ctx, id); !out.Retry() || de.intents.status(id) != "pending" || !strings.HasSuffix(out.Why, "（且記不下失敗：injected）") {
		t.Fatalf("%v", out)
	}
	de.intents.recordFails = false
	delete(de.world.softErr, kid)
	if out := de.rec.DriveOnce(ctx, id); !out.Finished() || !de.deleted(kid) || de.intents.status(id) != "done" {
		t.Fatalf("child 補完軟刪：%v", out)
	}
}

func TestAMissingBotSnapshotDoesNotCompleteWhileAChildIsLive(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	de.decideBot(parent)
	for payload, want := range map[string]string{
		`{"requested_by":"test"}`:                  "delete intent has no bot snapshot array",
		`{"bots":{}}`:                              "delete intent has no bot snapshot array",
		`{"bots":[{"managed_by":"child"}]}`:        "delete intent bot snapshot has no string id",
		`{"bots":[{"id":"x"}]}`:                    "delete intent bot snapshot has no string managed_by",
		`{"bots":[{"id":7,"managed_by":"child"}]}`: "delete intent bot snapshot has no string id",
		`not json`: "invalid delete intent payload: ",
	} {
		id := de.intents.add("delete_bot", parent, "local", payload)
		out := de.rec.DriveOnce(context.Background(), id)
		if !out.Retry() || !strings.HasPrefix(out.Why, want) || de.intents.status(id) != "pending" || de.deleted(kid) {
			t.Fatalf("%s: missing `bots` snapshot must remain retryable: %v", payload, out)
		}
		de.intents.set(id, func(i *Intent) { i.Status = "abandoned" })
	}
}

func TestInterruptedDeleteRecoveryRevokesTheShareCapabilitiesOrRetries(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	de.decideBot(parent)
	de.world.shareErr[parent] = errors.New("db locked")
	id := de.interrupted("delete_bot", parent, botSnapshot(kid, "child"))
	ctx := context.Background()
	if out := de.rec.DriveOnce(ctx, id); !out.Retry() || out.Why != "cannot revoke bot share "+parent+": db locked" || len(de.world.stopped) != 0 {
		t.Fatalf("%v", out)
	}
	delete(de.world.shareErr, parent)
	de.world.shareErr[kid] = errors.New("db locked")
	if out := de.rec.DriveOnce(ctx, id); !out.Retry() || out.Why != "cannot revoke child share "+kid+": db locked" || de.deleted(kid) {
		t.Fatalf("%v", out)
	}
	delete(de.world.shareErr, kid)
	if out := de.rec.DriveOnce(ctx, id); !out.Finished() || de.intents.status(id) != "done" {
		t.Fatalf("%v", out)
	}
	de.exec("UPDATE projects SET deleted_at=? WHERE id='p-far'", db.Now())
	de.world.shareErr["p-far"] = errors.New("db locked")
	pid := de.interrupted("delete_project", "p-far", botSnapshot())
	if out := de.rec.DriveOnce(ctx, pid); !out.Retry() || out.Why != "cannot revoke project shares: db locked" {
		t.Fatalf("%v", out)
	}
}

func TestAnUnconfirmedStopKeepsTheDirectoryAndAVanishedSnapshotBotIsSkipped(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	de.decideBot(parent)
	de.world.stopErr[kid] = errors.New("stop_not_confirmed")
	de.world.stopErr[parent] = errors.New("active_run_unreadable")
	id := de.interrupted("delete_bot", parent, botSnapshot("ghost", "child", kid, "child"))
	if out := de.rec.DriveOnce(context.Background(), id); !out.Finished() || de.intents.status(id) != "done" || !de.deleted(kid) {
		t.Fatalf("%v", out)
	}
	if len(de.world.purged) != 0 || !reflect.DeepEqual(de.world.botShares, []string{parent, "ghost", kid}) || !reflect.DeepEqual(de.world.stopped, []string{kid, parent}) {
		t.Fatalf("an unconfirmed stop keeps the directory: purged=%v shares=%v stopped=%v", de.world.purged, de.world.botShares, de.world.stopped)
	}
}

func TestDeleteRecoveryOnlyDrivesDeleteIntentsOfThatHostAndLeavesOthersIntentsAlone(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	de.decideBot(parent)
	far := de.interrupted("delete_bot", parent, botSnapshot(kid, "child"))
	de.intents.set(far, func(i *Intent) { i.Host = "far" })
	restart := de.interrupted("restart", parent, `{}`)
	promote := de.interrupted("promote", kid, `{}`)
	other := "boot-2"
	held := de.interrupted("delete_bot", parent, botSnapshot(kid, "child"))
	de.intents.set(held, func(i *Intent) { i.Status = "done"; i.OwnerBoot = &other })
	de.intents.openFails = 1
	de.rec.RecoverHost(context.Background(), "local")
	de.rec.RecoverHost(context.Background(), "local")
	for _, id := range []string{far, restart, promote} {
		if de.intents.status(id) != "running" || de.intents.attempts(id) != 1 {
			t.Fatalf("%s must not be claimed", id)
		}
	}
	if out := de.rec.DriveOnce(context.Background(), held); !out.Finished() || de.deleted(kid) {
		t.Fatal("an intent somebody already finished is left alone")
	}
	unknown := de.interrupted("delete_everything", parent, botSnapshot())
	if out := de.rec.DriveOnce(context.Background(), unknown); !out.Retry() || out.Why != "unknown delete intent kind delete_everything" {
		t.Fatalf("%v", out)
	}
	if out := de.rec.DriveOnce(context.Background(), "no-such-intent"); !out.Finished() {
		t.Fatal("a vanished intent is finished")
	}
}

func TestALiveHandlerThatFinishedWhileRecoveryWaitedForTheLocksWins(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	de.decideBot(parent)
	id := de.interrupted("delete_bot", parent, botSnapshot(kid, "child"))
	held, err := de.locks.LockBot(context.Background(), ports.BotID(kid))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan Outcome, 1)
	go func() { done <- de.rec.DriveOnce(context.Background(), id) }()
	eventually(t, "recovery claims the intent", func() bool { return de.intents.attempts(id) == 2 })
	de.intents.set(id, func(i *Intent) { i.Status = "done" })
	held.Unlock()
	if out := <-done; !out.Finished() || de.deleted(kid) || len(de.world.stopped) != 0 {
		t.Fatalf("%v", out)
	}
}

func TestSpawnRetryRecordsTheFailureAndKeepsDrivingUntilTheDeleteIsDone(t *testing.T) {
	de := newDeleteEnv(t)
	parent, kid := de.parentAndChild()
	de.decideBot(parent)
	id := de.intents.add("delete_bot", parent, "local", botSnapshot(kid, "child"))
	boot := "boot-2"
	de.intents.set(id, func(i *Intent) { i.Status, i.OwnerBoot, i.Attempts = "running", &boot, 1 })
	de.rec.SpawnRetry(id, "some bot cleanup could not be completed")
	eventually(t, "the background retry completes the delete", func() bool { return de.intents.status(id) == "done" })
	if !de.deleted(kid) {
		t.Fatal("child soft-deleted by the retry")
	}
	spent := de.intents.add("delete_bot", parent, "local", botSnapshot(kid, "child"))
	de.intents.set(spent, func(i *Intent) { i.Status, i.OwnerBoot, i.Attempts = "running", &boot, MaxIntentAttempts })
	de.rec.SpawnRetry(spent, "still failing")
	eventually(t, "an exhausted intent is failed, not retried", func() bool { return de.intents.status(spent) == "failed" })
	stuck := de.intents.add("delete_bot", parent, "local", botSnapshot(kid, "child"))
	de.intents.set(stuck, func(i *Intent) { i.Status, i.OwnerBoot, i.Attempts = "running", &boot, 1 })
	de.intents.recordFails = true
	de.rec.SpawnRetry(stuck, "cannot be recorded")
	eventually(t, "an unrecordable failure is handed back and still retried", func() bool { return de.intents.status(stuck) == "done" })
}

func TestBeginAbandonAndCompleteFollowTheRustHandlers(t *testing.T) {
	de := newDeleteEnv(t)
	ctx := context.Background()
	id, err := de.rec.Begin(ctx, "delete_project", "p-2235", "local", map[string]any{"bots": []any{}})
	if err != nil || de.intents.status(id) != "running" || de.intents.attempts(id) != 1 {
		t.Fatalf("%v", err)
	}
	if out := de.rec.DriveOnce(ctx, id); !out.Finished() {
		t.Fatalf("%v", out)
	}
	id2, _ := de.rec.Begin(ctx, "delete_bot", "b", "local", nil)
	de.rec.Abandon(ctx, id2, "checkpoint failed; rolled back")
	id3, _ := de.rec.Begin(ctx, "delete_bot", "c", "local", nil)
	de.rec.Complete(ctx, id3)
	if de.intents.status(id2) != "abandoned" || de.intents.status(id3) != "done" {
		t.Fatal("abandon/complete")
	}
	bad, err := NewDeleteRecovery(DeleteDeps{Store: de.store, Intents: de.intents, Begin: fakeBeginner{f: de.intents, err: errors.New("disk full")}, World: de.world, Locks: de.locks, Events: de.events, BootID: "boot-2"})
	if err != nil {
		t.Fatal(err)
	}
	defer bad.Close()
	_, err = bad.Begin(ctx, "delete_bot", "d", "local", nil)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream || lc.Message != "cannot record the delete_bot intent: disk full" {
		t.Fatalf("fail closed: %v", err)
	}
}

type storeIntents struct{ s *intents.Store }

func (a storeIntents) InsertClaimed(ctx context.Context, kind, subject, host string, payload any, ttl int64, boot string) (string, bool, error) {
	return a.s.InsertClaimed(ctx, kind, subject, host, payload, ttl, boot)
}

func TestBeginNeverExposesAPendingIntentForRecoveryToClaim(t *testing.T) {
	de := newDeleteEnv(t)
	de.exec("INSERT INTO supervisors (id, created_at, updated_at) VALUES (?, ?, ?)", supervisorinbox.SupervisorID, "2026-01-01T00:00:00.000Z", "2026-01-01T00:00:00.000Z")
	if _, err := de.raw.Exec("CREATE TRIGGER refuse_pending_intent BEFORE INSERT ON intents WHEN NEW.status = 'pending' BEGIN SELECT RAISE(ABORT, 'pending is claimable by recover_host'); END"); err != nil {
		t.Fatal(err)
	}
	store := &intents.Store{Core: de.store, Inbox: intents.SupervisorInbox{}}
	rec, err := NewDeleteRecovery(DeleteDeps{Store: de.store, Intents: de.intents, Begin: storeIntents{store}, World: de.world, Locks: de.locks, Events: de.events, BootID: "boot-2"})
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	ctx := context.Background()
	id, err := rec.Begin(ctx, "delete_project", "p-2235", "local", map[string]any{"bots": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	got := de.strings("SELECT status || '|' || owner_boot || '|' || attempts || '|' || CAST((julianday(expires_at) - julianday(created_at)) * 86400 + 0.5 AS INTEGER) FROM intents WHERE id=?", id)
	if !reflect.DeepEqual(got, []string{"running|boot-2|1|3600"}) {
		t.Fatalf("%v", got)
	}
	claimed, err := store.Claim(ctx, id, "boot-2")
	if err != nil || claimed {
		t.Fatal("同一顆 boot 的 recovery 認領不到：handler 自己握著")
	}
}

func TestBeginClaimsAnAlreadyOpenIntentInPlace(t *testing.T) {
	de := newDeleteEnv(t)
	store := &intents.Store{Core: de.store, Inbox: intents.SupervisorInbox{}}
	ctx := context.Background()
	var open string
	if err := de.store.Write(ctx, func(q db.CoreConn) error {
		var err error
		open, err = intents.InsertPendingOn(ctx, q, "delete_bot", "b-2235", "local", map[string]any{"bots": []any{}}, 3600)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rec, err := NewDeleteRecovery(DeleteDeps{Store: de.store, Intents: de.intents, Begin: storeIntents{store}, World: de.world, Locks: de.locks, Events: de.events, BootID: "boot-2"})
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	id, err := rec.Begin(ctx, "delete_bot", "b-2235", "local", map[string]any{"bots": []any{}})
	if err != nil || id != open {
		t.Fatalf("%v %s %s", err, id, open)
	}
	if got := de.strings("SELECT status || '|' || owner_boot || '|' || attempts FROM intents WHERE id=?", id); !reflect.DeepEqual(got, []string{"running|boot-2|1"}) {
		t.Fatalf("%v", got)
	}
}

func TestAZeroOrIncompleteDeleteRecoveryFailsClosed(t *testing.T) {
	de := newDeleteEnv(t)
	full := de.rec.deps
	for name, strip := range map[string]func(*DeleteDeps){
		"store": func(d *DeleteDeps) { d.Store = nil }, "intents": func(d *DeleteDeps) { d.Intents = nil }, "begin": func(d *DeleteDeps) { d.Begin = nil },
		"world": func(d *DeleteDeps) { d.World = nil }, "locks": func(d *DeleteDeps) { d.Locks = nil }, "events": func(d *DeleteDeps) { d.Events = nil },
		"boot": func(d *DeleteDeps) { d.BootID = "" },
	} {
		d := full
		strip(&d)
		if r, err := NewDeleteRecovery(d); err != ErrNotReady || r != nil {
			t.Fatalf("missing %s must fail closed", name)
		}
	}
	ctx := context.Background()
	for _, r := range []*DeleteRecovery{nil, {}} {
		r.RecoverHost(ctx, "local")
		r.SpawnRetry("x", "y")
		r.Abandon(ctx, "x", "y")
		r.Complete(ctx, "x")
		r.Close()
		if out := r.DriveOnce(ctx, "x"); !out.Retry() {
			t.Fatal("a zero recovery never reports Finished")
		}
		if _, err := r.Begin(ctx, "delete_bot", "x", "local", nil); err != ErrNotReady {
			t.Fatal("a zero recovery cannot begin")
		}
	}
}

func TestDeleteIntentRecoveryMatchesTheRustSourcesVerbatim(t *testing.T) {
	src := readRustSource(t, "../../../../daemon/src/delete_intents.rs")
	for _, s := range []string{
		"const DELETE_INTENT_TTL_SECS: i64 = 60 * 60;",
		`format!("cannot record the {kind} intent: {e:#}")`,
		`(i.kind == "delete_bot" || i.kind == "delete_project") && i.host == host`,
		`format!("cannot inspect an unclaimed intent: {e:#}")`,
		`format!("cannot claim the intent: {e:#}")`,
		`format!("cannot read the intent: {e:#}")`,
		`format!("unknown delete intent kind {other}")`,
		`format!("{why}（且記不下失敗：{e:#}）")`,
		`format!("{why}（且記不下失敗：{e:#}；改寫回 pending 也失敗：{e2:#}）")`,
		`format!("invalid delete intent payload: {e}")`,
		`"delete intent has no bot snapshot array"`,
		`"delete intent bot snapshot has no string id"`,
		`"delete intent bot snapshot has no string managed_by"`,
		`"the bot is gone from config.toml but its soft delete is not projected yet"`,
		`"the project is gone from config.toml but its soft delete is not projected yet"`,
		`"` + whyNeverDecided + `"`,
		`format!("bot:{b}")`,
		`format!("group:{project_id}")`,
		`format!("cannot revoke bot share {parent}: {e}")`,
		`format!("cannot revoke child share {cid}: {e}")`,
		`format!("cannot revoke project shares: {e}")`,
		`format!("cannot soft-delete child {cid}: {e}")`,
		`format!("cannot soft-delete child {bid}: {e}")`,
		`format!("user bot {bid} is not soft-deleted yet (projection pending)")`,
		`if b.managed_by != "child" && !in_config_bot(app, &parent).await {`,
		`app.emit("bot_changed", json!({"bot_id": cid})).await;`,
		`app.emit("project_changed", json!({"project_id": project_id})).await;`,
	} {
		if !strings.Contains(src, collapseSpace(s)) {
			t.Errorf("delete_intents.rs drifted: %s", s)
		}
	}
	if DeleteIntentTTLSecs != 3600 {
		t.Error("TTL drifted")
	}
}
