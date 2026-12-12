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

const promoteSID = "11111111-2222-3333-4444-555555555555"

type fakePromoteWorld struct {
	intents     IntentStore
	preserveErr error
	e           *env
	mu          sync.Mutex
	cfg         map[string]bool
	calls       []string
	preserved   []any
	finalized   []string
	identities  [][2]*FileIdentity
	created     []PromotedBot
	finalErr    error
	createErr   error
	startErr    error
	finalCheck  func() error
	startCheck  func() error
	retireErr   error
	retention   int
	purged      []string
}

func (w *fakePromoteWorld) note(s string) {
	w.mu.Lock()
	w.calls = append(w.calls, s)
	w.mu.Unlock()
}

func (w *fakePromoteWorld) RollbackPromote(ctx context.Context, id string, p map[string]any, why string) error {
	w.note("preserve")
	w.mu.Lock()
	w.preserved, _ = p["created"].([]any)
	w.mu.Unlock()
	if w.preserveErr != nil {
		return w.preserveErr
	}
	return w.intents.Abandon(ctx, id, why)
}

func (w *fakePromoteWorld) FinalizeStagedTranscript(_ context.Context, _ string, _ map[string]any, source, dest, session string, src, staged *FileIdentity) error {
	w.note("finalize")
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.finalErr != nil {
		return w.finalErr
	}
	if w.finalCheck != nil {
		if err := w.finalCheck(); err != nil {
			return err
		}
	}
	w.finalized = append(w.finalized, source+"→"+dest+"#"+session)
	w.identities = append(w.identities, [2]*FileIdentity{src, staged})
	return nil
}

func (w *fakePromoteWorld) ConfigHasBot(_ context.Context, id string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cfg[id]
}

func (w *fakePromoteWorld) CreatePromotedBot(_ context.Context, bot PromotedBot) error {
	w.note("create")
	w.mu.Lock()
	err := w.createErr
	if err == nil {
		w.created = append(w.created, bot)
		w.cfg[bot.NewID] = true
	}
	w.mu.Unlock()
	if err != nil {
		return err
	}
	w.e.exec("INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, created_at) VALUES (?,?,?,'claude','[]',0,1,'tok',?)",
		bot.NewID, bot.ProjectID, bot.Name, db.Now())
	return nil
}

func (w *fakePromoteWorld) StartPromoted(_ context.Context, id string) error {
	w.note("start")
	w.mu.Lock()
	err := w.startErr
	w.mu.Unlock()
	if err != nil {
		return err
	}
	if w.startCheck != nil {
		if err := w.startCheck(); err != nil {
			return err
		}
	}
	w.e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES (?,?,'running','idle',?)", db.NewULID(), id, db.Now())
	return nil
}

func (w *fakePromoteWorld) RetireChild(_ context.Context, id, why, _ string) (bool, error) {
	w.note("retire:" + why)
	w.mu.Lock()
	err := w.retireErr
	w.mu.Unlock()
	if err != nil {
		return false, err
	}
	if w.e.scalar("SELECT COUNT(*) FROM bots WHERE id=? AND deleted_at IS NULL", id) == int64(0) {
		return false, nil
	}
	w.e.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), id)
	return true, nil
}

func (w *fakePromoteWorld) ScheduleRetentionAfterDelete() {
	w.mu.Lock()
	w.retention++
	w.mu.Unlock()
}

func (w *fakePromoteWorld) PurgeBotDir(_ context.Context, id, host string) {
	w.mu.Lock()
	w.purged = append(w.purged, id+"@"+host)
	w.mu.Unlock()
}

type fakePromoteIntents struct{ *fakeIntents }

func (f fakePromoteIntents) ClaimPromoteRecovery(_ context.Context, id, boot string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.rows[id]
	if i == nil || i.Kind != kindPromote || (i.Status != "pending" && i.Status != "running") {
		return false, nil
	}
	i.Status, i.OwnerBoot = "running", &boot
	if f.claimObserver != nil {
		f.claimObserver(id)
	}
	return true, nil
}

func (f fakePromoteIntents) RecordPromoteRecoveryFailure(_ context.Context, id, boot, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recordFails {
		return false, errors.New("injected")
	}
	i := f.rows[id]
	if i == nil || i.Status != "running" || strOr(i.OwnerBoot) != boot {
		return false, nil
	}
	i.Attempts++
	if i.Attempts >= MaxIntentAttempts {
		i.Status = "failed"
		f.notified = append(f.notified, id)
		return true, nil
	}
	i.Status = "pending"
	return false, nil
}

type promoteEnv struct {
	*env
	rec     *PromoteRecovery
	intents fakePromoteIntents
	world   *fakePromoteWorld
	events  *recorder
	locks   *appstate.BotLocks
	child   string
	newID   string
}

func newPromoteEnv(t *testing.T) *promoteEnv {
	t.Helper()
	e := newEnv(t)
	pe := &promoteEnv{env: e, intents: fakePromoteIntents{newIntents()}, world: &fakePromoteWorld{e: e, cfg: map[string]bool{}}, events: newRecorder(), locks: appstate.NewBotLocks(), newID: "new-bot"}
	pe.world.intents = pe.intents
	rec, err := NewPromoteRecovery(PromoteDeps{Store: e.store, Intents: pe.intents, World: pe.world, Locks: pe.locks, Events: pe.events, BootID: "boot-2"})
	if err != nil {
		t.Fatal(err)
	}
	rec.delay = func(int) time.Duration { return 5 * time.Millisecond }
	t.Cleanup(rec.Close)
	pe.rec = rec
	parent := pe.bot("alfa", "claude", "p-local")
	pe.child = pe.bot("kid", "claude", "p-local")
	pe.exec("UPDATE bots SET managed_by='child', parent_bot_id=? WHERE id=?", parent, pe.child)
	pe.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at) VALUES ('child-run',?,'running','idle',?,'/src/s.jsonl',?)",
		pe.child, promoteSID, db.Now())
	return pe
}

func (pe *promoteEnv) stopChild() {
	pe.exec("UPDATE runs SET state='stopped', ended_at=? WHERE id='child-run'", db.Now())
}

func (pe *promoteEnv) payload(extra string) string {
	return fmt.Sprintf(`{"new_id":%q,"name":"kid-top","project_id":"p-local","session_id":%q,"dest":"/dest/s.jsonl","created":["/dest","/dest/s.jsonl"]%s}`, pe.newID, promoteSID, extra)
}

func (pe *promoteEnv) interrupted(payload string) string {
	id := pe.intents.add("promote", pe.child, "local", payload)
	old := "boot-1"
	pe.intents.set(id, func(i *Intent) { i.Status, i.OwnerBoot, i.Attempts = "running", &old, 1 })
	return id
}

func (pe *promoteEnv) childDeleted() bool {
	return pe.scalar("SELECT COUNT(*) FROM bots WHERE id=? AND deleted_at IS NOT NULL", pe.child) == int64(1)
}

func (pe *promoteEnv) newRuns() int64 {
	return pe.scalar("SELECT COUNT(*) FROM runs WHERE bot_id=?", pe.newID).(int64)
}

func TestAPromoteKilledAfterTheChildStoppedIsCompletedOnBoot(t *testing.T) {
	for _, point := range []string{"promote_after_stop", "promote_after_create", "promote_after_start"} {
		t.Run(point, func(t *testing.T) {
			pe := newPromoteEnv(t)
			pe.stopChild()
			if point != "promote_after_stop" {
				if err := pe.world.CreatePromotedBot(context.Background(), PromotedBot{ProjectID: "p-local", NewID: pe.newID, Name: "kid-top"}); err != nil {
					t.Fatal(err)
				}
			}
			if point == "promote_after_start" {
				if err := pe.rec.seedSessionRun(context.Background(), pe.child, pe.newID, promoteSID, "/dest/s.jsonl"); err != nil {
					t.Fatal(err)
				}
				if err := pe.world.StartPromoted(context.Background(), pe.newID); err != nil {
					t.Fatal(err)
				}
			}
			pe.world.mu.Lock()
			pe.world.calls, pe.world.created = nil, nil
			pe.world.mu.Unlock()
			id := pe.interrupted(pe.payload(`,"model":"opus","effort":null`))
			ctx := context.Background()
			pe.rec.RecoverHost(ctx, "local")
			if !pe.childDeleted() || pe.intents.status(id) != "done" || pe.activeRunID(pe.newID) == "" {
				t.Fatalf("child 收掉了、新 bot 起來了: %v", pe.world.calls)
			}
			runs := pe.newRuns()
			pe.rec.RecoverHost(ctx, "local")
			var wg sync.WaitGroup
			for range 2 {
				wg.Add(1)
				go func() { defer wg.Done(); pe.rec.RecoverHost(ctx, "local") }()
			}
			wg.Wait()
			if pe.newRuns() != runs || runs != 2 || pe.scalar("SELECT COUNT(*) FROM bots WHERE id=?", pe.newID) != int64(1) {
				t.Fatalf("冪等，沒有多種／多起／多建：%d", runs)
			}
			want := map[string][]string{
				"promote_after_stop":   {"finalize", "create", "start", "retire:promote_recovered"},
				"promote_after_create": {"finalize", "start", "retire:promote_recovered"},
				"promote_after_start":  {"retire:promote_recovered"},
			}[point]
			if !reflect.DeepEqual(pe.world.calls, want) {
				t.Fatalf("steps %v, want %v", pe.world.calls, want)
			}
			if point == "promote_after_stop" {
				c := pe.world.created[0]
				if c.Child.ID != pe.child || c.Name != "kid-top" || c.ProjectID != "p-local" || opt(c.Model) != "opus" || c.Effort != nil {
					t.Fatalf("the target bot is created from the payload: %+v", c)
				}
			}
			if pe.world.retention != 1 || !reflect.DeepEqual(pe.world.purged, []string{pe.child + "@local"}) {
				t.Fatalf("retention=%d purged=%v", pe.world.retention, pe.world.purged)
			}
			var got []string
			for _, ev := range pe.events.snapshot() {
				for _, v := range ev.data {
					got = append(got, ev.kind+":"+v.(string))
				}
			}
			if !reflect.DeepEqual(got, []string{"bot_changed:" + pe.child, "bot_changed:" + pe.newID, "project_changed:p-local"}) {
				t.Fatalf("events %v", got)
			}
		})
	}
}

func TestAPromoteKilledBeforeTheChildWasStoppedIsAbandonedAndTheCopyPreserved(t *testing.T) {
	pe := newPromoteEnv(t)
	id := pe.interrupted(pe.payload(""))
	pe.rec.RecoverHost(context.Background(), "local")
	if pe.intents.status(id) != "abandoned" || pe.childDeleted() || pe.activeRunID(pe.child) == "" {
		t.Fatal("child 照跑")
	}
	if !reflect.DeepEqual(pe.world.preserved, []any{"/dest", "/dest/s.jsonl"}) || !reflect.DeepEqual(pe.world.calls, []string{"preserve"}) {
		t.Fatalf("收回須傳遞所有建立項目：%v %v", pe.world.preserved, pe.world.calls)
	}
}

func TestAPromoteThatCannotBeCompletedGivesUpAndTellsAGM(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	pe.world.startErr = ports.NewLcConflict("native_resume_unavailable", nil)
	id := pe.interrupted(pe.payload(""))
	ctx := context.Background()
	for want := int64(2); want <= MaxIntentAttempts; want++ {
		out := pe.rec.DriveOnce(ctx, id)
		if out.Retry() != (want < MaxIntentAttempts) || pe.intents.attempts(id) != want {
			t.Fatalf("failure %d: out=%v attempts=%d", want, out, pe.intents.attempts(id))
		}
	}
	pe.rec.DriveOnce(ctx, id)
	starts := 0
	for _, call := range pe.world.calls {
		if call == "start" {
			starts++
		}
	}
	if pe.intents.status(id) != "failed" || !reflect.DeepEqual(pe.intents.notified, []string{id}) ||
		pe.childDeleted() || pe.newRuns() != 1 || starts != int(MaxIntentAttempts-1) {
		t.Fatalf("status=%s inbox=%v calls=%v", pe.intents.status(id), pe.intents.notified, pe.world.calls)
	}
}

func TestAPromoteWhoseFailureCannotBeRecordedIsStillRetriedByTheSameBoot(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	pe.world.startErr = errors.New("no transcript")
	pe.intents.recordFails, pe.intents.ownedFails = true, true
	id := pe.interrupted(pe.payload(""))
	ctx := context.Background()
	out := pe.rec.DriveOnce(ctx, id)
	if !out.Retry() || pe.intents.status(id) != "running" || !strings.HasPrefix(out.Why, "cannot start the promoted bot: no transcript（且記不下失敗：") {
		t.Fatalf("%v", out)
	}
	if out := pe.rec.DriveOnce(ctx, id); !out.Retry() {
		t.Fatal("同一顆 boot 的下一輪要續做，不是 Finished")
	}
	pe.intents.recordFails, pe.intents.ownedFails = false, false
	if out := pe.rec.DriveOnce(ctx, id); !out.Retry() || pe.intents.status(id) != "pending" {
		t.Fatalf("失敗記下來了，之後照 MAX_ATTEMPTS 收斂：%v", out)
	}
}

func TestASeedStraddlingAMillisecondStillStartsThePromotedBot(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	pe.rec.beforeSeed = func(string) { time.Sleep(5 * time.Millisecond) }
	id := pe.interrupted(pe.payload(""))
	pe.rec.RecoverHost(context.Background(), "local")
	seeded := pe.strings("SELECT started_at || '|' || ended_at || '|' || state || '|' || agent_status || '|' || native_session_id || '|' || transcript_path FROM runs WHERE bot_id = ? AND state='stopped'", pe.newID)
	if len(seeded) != 1 {
		t.Fatalf("%v", seeded)
	}
	parts := strings.Split(seeded[0], "|")
	if parts[0] != parts[1] || parts[2] != "stopped" || parts[3] != "idle" || parts[4] != promoteSID || parts[5] != "/dest/s.jsonl" {
		t.Fatalf("種的那列兩欄同一個時間戳：%v", parts)
	}
	if pe.activeRunID(pe.newID) == "" || pe.intents.status(id) != "done" {
		t.Fatal("目標 bot 真的起來了")
	}
}

func TestPromoteRecoveryRestartsAfterAFailedStart(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	if err := pe.world.CreatePromotedBot(context.Background(), PromotedBot{ProjectID: "p-local", NewID: pe.newID, Name: "kid-top"}); err != nil {
		t.Fatal(err)
	}
	if err := pe.rec.seedSessionRun(context.Background(), pe.child, pe.newID, promoteSID, "/dest/s.jsonl"); err != nil {
		t.Fatal(err)
	}
	pe.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at, ended_at) VALUES ('failed-run',?,'exited','unknown','2026-01-01T00:00:00.000Z','2026-01-01T00:00:01.000Z')", pe.newID)
	pe.world.mu.Lock()
	pe.world.calls = nil
	pe.world.mu.Unlock()
	id := pe.interrupted(pe.payload(""))
	pe.rec.RecoverHost(context.Background(), "local")
	if pe.intents.status(id) != "done" || pe.activeRunID(pe.newID) == "" || !pe.childDeleted() {
		t.Fatalf("啟動失敗的那次之後補完要再啟動並收尾：status=%s calls=%v", pe.intents.status(id), pe.world.calls)
	}
	if !reflect.DeepEqual(pe.world.calls, []string{"finalize", "start", "retire:promote_recovered"}) {
		t.Fatalf("steps %v", pe.world.calls)
	}
}

func TestPromoteRecoverySkipsFinalizeWhenTheNewBotAlreadyRan(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	if err := pe.world.CreatePromotedBot(context.Background(), PromotedBot{ProjectID: "p-local", NewID: pe.newID, Name: "kid-top"}); err != nil {
		t.Fatal(err)
	}
	pe.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at, ended_at) VALUES ('real-run',?,'stopped','idle',?,'/dest/s.jsonl','2026-01-01T00:00:00.000Z','2026-01-01T00:01:00.000Z')", pe.newID, promoteSID)
	pe.world.mu.Lock()
	pe.world.calls = nil
	pe.world.mu.Unlock()
	id := pe.interrupted(pe.payload(""))
	pe.rec.RecoverHost(context.Background(), "local")
	if pe.intents.status(id) != "done" || !pe.childDeleted() {
		t.Fatalf("新 bot 已寫過對話，中斷後補完要能直接收尾：status=%s calls=%v", pe.intents.status(id), pe.world.calls)
	}
	if !reflect.DeepEqual(pe.world.calls, []string{"retire:promote_recovered"}) {
		t.Fatalf("已起過就不可再 finalize 複本（會蓋掉新 bot 的對話）：%v", pe.world.calls)
	}
}

func TestR2PromoteRecoveryRetiredOnlyEnqueuesScan(t *testing.T) {
	for _, alreadyGone := range []bool{false, true} {
		t.Run(fmt.Sprint(alreadyGone), func(t *testing.T) {
			pe := newPromoteEnv(t)
			pe.stopChild()
			if alreadyGone {
				pe.rec.beforeSeed = func(child string) { pe.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), child) }
			}
			id := pe.interrupted(pe.payload(""))
			if out := pe.rec.DriveOnce(context.Background(), id); !out.Finished() || pe.intents.status(id) != "done" {
				t.Fatalf("%v", out)
			}
			want := 1
			if alreadyGone {
				want = 0
			}
			if pe.world.retention != want || len(pe.world.purged) != 1 {
				t.Fatalf("retention=%d purged=%v", pe.world.retention, pe.world.purged)
			}
		})
	}
}

func TestPromoteRecoveryFinalizesTheOwnedCopyBeforeNativeResume(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	id := pe.interrupted(pe.payload(`,"model":null,"effort":null,"source":"/payload/src.jsonl","source_identity":{"dev":66306,"ino":18446744073709551615},"staged_identity":{"dev":1,"ino":2,"extra":true}`))
	if out := pe.rec.DriveOnce(context.Background(), id); !out.Finished() {
		t.Fatalf("%v", out)
	}
	w := pe.world
	if !reflect.DeepEqual(w.calls, []string{"finalize", "create", "start", "retire:promote_recovered"}) {
		t.Fatalf("recovery must refresh before seeding or starting: %v", w.calls)
	}
	if !reflect.DeepEqual(w.finalized, []string{"/payload/src.jsonl→/dest/s.jsonl#" + promoteSID}) {
		t.Fatalf("%v", w.finalized)
	}
	ids := w.identities[0]
	if *ids[0] != (FileIdentity{Dev: 66306, Ino: 18446744073709551615}) || *ids[1] != (FileIdentity{Dev: 1, Ino: 2}) {
		t.Fatalf("identities %+v %+v", ids[0], ids[1])
	}
	if got := pe.strings("SELECT transcript_path FROM runs WHERE bot_id = ? AND native_session_id = ? ORDER BY rowid DESC LIMIT 1", pe.newID, promoteSID); !reflect.DeepEqual(got, []string{"/dest/s.jsonl"}) {
		t.Fatalf("seeded %v", got)
	}
}

func TestAStoppedPromoteRecoveredBeforeFinalSyncUsesTheChildsRecordedTranscript(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	pe.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at, ended_at) VALUES ('older',?,'stopped','idle',?,'/src/older.jsonl','2020-01-01T00:00:00.000Z','2020-01-01T00:00:01.000Z')", pe.child, promoteSID)
	pe.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at, ended_at) VALUES ('other-session',?,'stopped','idle','another','/src/other.jsonl','2099-01-01T00:00:00.000Z','2099-01-01T00:00:01.000Z')", pe.child)
	id := pe.interrupted(pe.payload(""))
	if out := pe.rec.DriveOnce(context.Background(), id); !out.Finished() || pe.intents.status(id) != "done" {
		t.Fatalf("%v", out)
	}
	if !reflect.DeepEqual(pe.world.finalized, []string{"/src/s.jsonl→/dest/s.jsonl#" + promoteSID}) || pe.world.identities[0] != [2]*FileIdentity{nil, nil} {
		t.Fatalf("%v", pe.world.finalized)
	}
	pe2 := pe.interrupted(pe.payload(""))
	pe.exec("UPDATE runs SET transcript_path=NULL WHERE bot_id=?", pe.child)
	pe.intents.set(pe2, func(i *Intent) { i.Status = "pending" })
	if out := pe.rec.DriveOnce(context.Background(), pe2); !out.Retry() || out.Why != "the promote intent has no recorded source transcript" {
		t.Fatalf("%v", out)
	}
}

func TestPromoteRecoveryRefusesAnUnreadablePayloadOrIdentity(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	ctx := context.Background()
	for payload, want := range map[string]string{
		`not json`:       "the promote intent payload is unreadable",
		`{"new_id":"x"}`: "the promote intent payload is unreadable",
		`{"new_id":1,"name":"n","session_id":"s","dest":"d","project_id":"p"}`: "the promote intent payload is unreadable",
		pe.payload(`,"source_identity":7`):                                     "the promote intent has invalid source_identity: ",
		pe.payload(`,"source_identity":{"dev":1}`):                             "the promote intent has invalid source_identity: ",
		pe.payload(`,"staged_identity":{"dev":-1,"ino":2}`):                    "the promote intent has invalid staged_identity: ",
		pe.payload(`,"staged_identity":{"dev":1.5,"ino":2}`):                   "the promote intent has invalid staged_identity: ",
	} {
		id := pe.intents.add("promote", pe.child, "local", payload)
		out := pe.rec.DriveOnce(ctx, id)
		if !out.Retry() || !strings.HasPrefix(out.Why, want) || len(pe.world.calls) != 0 {
			t.Fatalf("%s: %v", payload, out)
		}
		pe.intents.set(id, func(i *Intent) { i.Status = "abandoned" })
	}
}

func TestPromoteRecoveryReportsEachStepThatCannotBeDone(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	ctx := context.Background()
	id := pe.interrupted(pe.payload(""))
	step := func(want string) {
		t.Helper()
		out := pe.rec.DriveOnce(ctx, id)
		if !out.Retry() || out.Why != want {
			t.Fatalf("want %q, got %v", want, out)
		}
		pe.intents.set(id, func(i *Intent) { i.Attempts = 1 })
	}
	pe.world.finalErr = errors.New("DestinationReplaced")
	step("cannot finalize the promoted transcript: DestinationReplaced")
	pe.world.finalErr, pe.world.createErr = nil, errors.New("not-in-config")
	step("cannot create the promoted bot: not-in-config")
	pe.world.createErr, pe.world.startErr = nil, ports.NewLcConflict("resume_required", nil)
	step(`cannot start the promoted bot: ` + lcDebug(pe.world.startErr))
	pe.world.startErr, pe.world.retireErr = nil, errors.New("boom")
	step("cannot retire the child: boom")
	pe.world.retireErr = nil
	if out := pe.rec.DriveOnce(ctx, id); !out.Finished() || pe.intents.status(id) != "done" || pe.newRuns() != 2 {
		t.Fatalf("%v", out)
	}
	gone := newPromoteEnv2(t, pe)
	if out := pe.rec.DriveOnce(ctx, gone); !out.Retry() || out.Why != "the child is gone and the target bot was never created" {
		t.Fatalf("%v", out)
	}
}

func newPromoteEnv2(t *testing.T, pe *promoteEnv) string {
	t.Helper()
	id := pe.intents.add("promote", "no-such-child", "local", strings.Replace(pe.payload(`,"source":"/s"`), pe.newID, "another-new", 1))
	return id
}

func TestPromoteRecoveryIsLocalOnlyAndLeavesOtherIntentsAlone(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	id := pe.interrupted(pe.payload(""))
	del := pe.intents.add("delete_bot", pe.child, "local", `{"bots":[]}`)
	ctx := context.Background()
	pe.rec.RecoverHost(ctx, "far")
	pe.intents.openFails = 1
	pe.rec.RecoverHost(ctx, "local")
	if pe.intents.status(id) != "running" || pe.intents.attempts(id) != 1 {
		t.Fatal("a remote host or an unreadable list recovers nothing")
	}
	pe.intents.set(id, func(i *Intent) { i.Host = "elsewhere" })
	pe.rec.RecoverHost(ctx, "local")
	if pe.intents.status(id) != "done" || pe.intents.status(del) != "pending" {
		t.Fatal("promote intents are recovered regardless of their host column; other kinds are not touched")
	}
}

func TestALiveHandlerThatFinishedThePromoteWhileRecoveryWaitedForTheLockWins(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	id := pe.interrupted(pe.payload(""))
	held, err := pe.locks.LockBot(context.Background(), ports.BotID(pe.child))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan Outcome, 1)
	claimed := make(chan struct{})
	pe.intents.claimObserver = func(string) { close(claimed) }
	go func() { done <- pe.rec.DriveOnce(context.Background(), id) }()
	<-claimed
	pe.intents.set(id, func(i *Intent) { i.Status = "done" })
	held.Unlock()
	if out := <-done; !out.Finished() || len(pe.world.calls) != 0 {
		t.Fatalf("%v %v", out, pe.world.calls)
	}
}

func TestPromoteSpawnRetryDrivesUntilFinished(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	pe.world.mu.Lock()
	pe.world.finalErr = errors.New("source busy")
	pe.world.mu.Unlock()
	id := pe.interrupted(pe.payload(""))
	pe.rec.SpawnRetry(id, "final transcript sync failed: source busy")
	eventually(t, "the retry runs", func() bool { return pe.intents.attempts(id) >= 3 })
	pe.world.mu.Lock()
	pe.world.finalErr = nil
	pe.world.mu.Unlock()
	eventually(t, "the promote completes", func() bool { return pe.intents.status(id) == "done" })
}

func TestAZeroOrIncompletePromoteRecoveryFailsClosed(t *testing.T) {
	pe := newPromoteEnv(t)
	full := pe.rec.deps
	for name, strip := range map[string]func(*PromoteDeps){
		"store": func(d *PromoteDeps) { d.Store = nil }, "intents": func(d *PromoteDeps) { d.Intents = nil }, "world": func(d *PromoteDeps) { d.World = nil },
		"locks": func(d *PromoteDeps) { d.Locks = nil }, "events": func(d *PromoteDeps) { d.Events = nil }, "boot": func(d *PromoteDeps) { d.BootID = "" },
	} {
		d := full
		strip(&d)
		if r, err := NewPromoteRecovery(d); err != ErrNotReady || r != nil {
			t.Fatalf("missing %s must fail closed", name)
		}
	}
	ctx := context.Background()
	for _, r := range []*PromoteRecovery{nil, {}} {
		r.RecoverHost(ctx, "local")
		r.SpawnRetry("x", "y")
		r.Close()
		if out := r.DriveOnce(ctx, "x"); !out.Retry() {
			t.Fatal("a zero recovery never reports Finished")
		}
	}
}

func TestPromoteIntentRecoveryMatchesTheRustSourcesVerbatim(t *testing.T) {
	src := readRustSource(t, "../../../../daemon/src/promote_intents.rs")
	for name, sql := range map[string]string{"sqlPromoteSource": sqlPromoteSource, "sqlPromoteSeed": sqlPromoteSeed, "sqlPromoteRuns": sqlPromoteRuns} {
		if !strings.Contains(src, `"`+collapseSpace(sql)+`"`) {
			t.Errorf("%s is not verbatim in promote_intents.rs: %s", name, sql)
		}
	}
	for _, s := range []string{
		`if host != LOCAL_HOST {`,
		`open.into_iter().filter(|i| i.kind == "promote")`,
		`"the promote intent payload is unreadable"`,
		`"the promote intent has no recorded source transcript"`,
		`format!("the promote intent has invalid {key}: {e}")`,
		`"` + whyChildNeverStopped + `"`,
		`format!("cannot finalize the promoted transcript: {x:?}")`,
		`"the child is gone and the target bot was never created"`,
		`format!("cannot create the promoted bot: {x:#}")`,
		`format!("cannot seed the session: {x}")`,
		`format!("cannot start the promoted bot: {x:?}")`,
		`format!("cannot retire the child: {x:#}")`,
		`"` + whyPromoteRecovered + `"`,
		`StartOpts { resume_native: true, resume_required: true, ..Default::default() }`,
		`for path in created.iter().rev() {`,
		`(s(&p, "new_id"), s(&p, "name"), s(&p, "session_id"), s(&p, "dest"), s(&p, "project_id"))`,
		`lifecycle::purge_bot_dir(app, &child_id, LOCAL_HOST).await;`,
		`format!("{why}（且記不下失敗：{e:#}）")`,
		`format!("{why}（且記不下失敗：{e:#}；改寫回 pending 也失敗：{e2:#}）")`,
	} {
		if !strings.Contains(src, collapseSpace(s)) {
			t.Errorf("promote_intents.rs drifted: %s", s)
		}
	}
	if !strings.Contains(readRustSource(t, "../../../../daemon/src/promote.rs"), collapseSpace(`pub(crate) struct FileIdentity { pub(crate) dev: u64, pub(crate) ino: u64, }`)) {
		t.Error("FileIdentity drifted")
	}
	if !strings.Contains(readRustSource(t, "../../../../crates/am-config/src/lib.rs"), `pub const LOCAL_HOST: &str = "local";`) || localHost != "local" {
		t.Error("LOCAL_HOST drifted")
	}
}

func TestOldPromoteWorkerDoesNotTouchTheNewAttemptsChildOrTranscript(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	old := pe.interrupted(pe.payload(""))
	beginProtectedRetireTest(pe.env, pe.child, "source", pe.newID)
	out := pe.rec.DriveOnce(context.Background(), old)
	if !out.Finished() || pe.intents.status(old) != "abandoned" || pe.childDeleted() || len(pe.world.calls) != 0 {
		t.Fatalf("superseded worker got past its fence: %v status=%s calls=%v", out, pe.intents.status(old), pe.world.calls)
	}
}

func TestPromoteRecoveryRestartsStartingWithoutPane(t *testing.T) {
	for _, pane := range []any{nil, ""} {
		t.Run(fmt.Sprintf("pane_%v", pane), func(t *testing.T) {
			pe := newPromoteEnv(t)
			pe.stopChild()
			if err := pe.world.CreatePromotedBot(context.Background(), PromotedBot{ProjectID: "p-local", NewID: pe.newID, Name: "kid-top"}); err != nil {
				t.Fatal(err)
			}
			if err := pe.rec.seedSessionRun(context.Background(), pe.child, pe.newID, promoteSID, "/dest/s.jsonl"); err != nil {
				t.Fatal(err)
			}
			pe.exec("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,started_at) VALUES ('interrupted',?,'starting','idle',?,'2026-01-01T00:00:00.000Z')", pe.newID, pane)
			pe.world.calls = nil
			pe.world.finalCheck = func() error {
				if guard, ok := pe.locks.TryLockBot(pe.newID); ok {
					guard.Unlock()
					return errors.New("finalize ran without the promoted bot lock")
				}
				return nil
			}
			pe.world.startCheck = func() error {
				guard, ok := pe.locks.TryLockBot(pe.newID)
				if !ok {
					return errors.New("promoted bot lock held during start")
				}
				guard.Unlock()
				return nil
			}
			id := pe.interrupted(pe.payload(""))
			if out := pe.rec.DriveOnce(context.Background(), id); !out.Finished() {
				t.Fatalf("outcome %v", out)
			}
			if !pe.childDeleted() || pe.intents.status(id) != "done" || !reflect.DeepEqual(pe.world.calls, []string{"finalize", "start", "retire:promote_recovered"}) {
				t.Fatalf("status=%s calls=%v", pe.intents.status(id), pe.world.calls)
			}
			if got := pe.strings("SELECT state || '|' || agent_status || '|' || (ended_at IS NOT NULL) FROM runs WHERE id='interrupted'"); !reflect.DeepEqual(got, []string{"exited|unknown|1"}) {
				t.Fatal(got)
			}
			pe.rec.DriveOnce(context.Background(), id)
			if pe.newRuns() != 3 || pe.scalar("SELECT COUNT(*) FROM bots WHERE id=?", pe.newID) != int64(1) {
				t.Fatalf("duplicate bot or run: %d", pe.newRuns())
			}
		})
	}
}

func (pe *promoteEnv) startingWithPane(t *testing.T) {
	t.Helper()
	pe.stopChild()
	if err := pe.world.CreatePromotedBot(context.Background(), PromotedBot{ProjectID: "p-local", NewID: pe.newID, Name: "kid-top"}); err != nil {
		t.Fatal(err)
	}
	pe.exec("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,started_at) VALUES ('interrupted',?,'starting','idle','p1','2026-01-01T00:00:00.000Z')", pe.newID)
	pe.world.calls = nil
}

func (pe *promoteEnv) assertWaiting(t *testing.T, id string, attempts int64, state string) {
	t.Helper()
	out := pe.rec.DriveOnce(context.Background(), id)
	if !out.Retry() || pe.intents.status(id) != "running" || pe.intents.attempts(id) != attempts ||
		len(pe.intents.notified) != 0 || pe.childDeleted() || len(pe.world.calls) != 0 {
		t.Fatalf("out=%v status=%s attempts=%d inbox=%v calls=%v", out, pe.intents.status(id),
			pe.intents.attempts(id), pe.intents.notified, pe.world.calls)
	}
	if got := pe.strings("SELECT state || '|' || agent_status || '|' || pane_id || '|' || (ended_at IS NULL) FROM runs WHERE bot_id=?", pe.newID); !reflect.DeepEqual(got, []string{state + "|idle|p1|1"}) {
		t.Fatalf("waiting changed runs: %v", got)
	}
}

func TestPromoteRecoveryWaitsForStartingWithPane(t *testing.T) {
	for _, state := range []string{"running", "exited"} {
		t.Run(state, func(t *testing.T) {
			pe := newPromoteEnv(t)
			pe.startingWithPane(t)
			now := time.Unix(1000, 0)
			pe.rec.now = func() time.Time { return now }
			id := pe.interrupted(pe.payload(""))
			for i := 0; i <= int(MaxIntentAttempts); i++ {
				pe.assertWaiting(t, id, 1, "starting")
				now = now.Add(RecoveryRetryDelay(i))
			}
			wantCalls := []string{"retire:promote_recovered"}
			if state == "running" {
				pe.exec("UPDATE runs SET state='running' WHERE id='interrupted'")
			} else {
				pe.exec("UPDATE runs SET state='exited', agent_status='unknown', ended_at=? WHERE id='interrupted'", db.Now())
				wantCalls = []string{"finalize", "start", "retire:promote_recovered"}
			}
			out := pe.rec.DriveOnce(context.Background(), id)
			if !out.Finished() || pe.intents.status(id) != "done" || !pe.childDeleted() ||
				!reflect.DeepEqual(pe.world.calls, wantCalls) || len(pe.intents.notified) != 0 {
				t.Fatalf("out=%v status=%s calls=%v inbox=%v", out, pe.intents.status(id), pe.world.calls, pe.intents.notified)
			}
		})
	}
}

func TestPromoteRecoveryCountsOneFailurePerWaitLimit(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.startingWithPane(t)
	now := time.Unix(1000, 0)
	pe.rec.now = func() time.Time { return now }
	id := pe.interrupted(pe.payload(""))
	ctx := context.Background()
	for attempts := int64(1); attempts < MaxIntentAttempts; attempts++ {
		pe.assertWaiting(t, id, attempts, "starting")
		now = now.Add(10*time.Minute - time.Second)
		pe.assertWaiting(t, id, attempts, "starting")
		now = now.Add(2 * time.Second)
		out := pe.rec.DriveOnce(ctx, id)
		if out.Retry() != (attempts+1 < MaxIntentAttempts) || pe.intents.attempts(id) != attempts+1 {
			t.Fatalf("after %d wait windows: out=%v status=%s attempts=%d", attempts, out, pe.intents.status(id), pe.intents.attempts(id))
		}
	}
	pe.rec.DriveOnce(ctx, id)
	if pe.intents.status(id) != "failed" || !reflect.DeepEqual(pe.intents.notified, []string{id}) ||
		pe.childDeleted() || len(pe.world.calls) != 0 {
		t.Fatalf("status=%s inbox=%v calls=%v", pe.intents.status(id), pe.intents.notified, pe.world.calls)
	}
}

func TestPromoteRecoveryRetriesFailedRestartWithoutPane(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.stopChild()
	if err := pe.world.CreatePromotedBot(context.Background(), PromotedBot{ProjectID: "p-local", NewID: pe.newID, Name: "kid-top"}); err != nil {
		t.Fatal(err)
	}
	if err := pe.rec.seedSessionRun(context.Background(), pe.child, pe.newID, promoteSID, "/dest/s.jsonl"); err != nil {
		t.Fatal(err)
	}
	pe.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES ('interrupted',?,'starting','idle','2026-01-01T00:00:00.000Z')", pe.newID)
	pe.world.calls, pe.world.startErr = nil, errors.New("start failed")
	id := pe.interrupted(pe.payload(""))
	if out := pe.rec.DriveOnce(context.Background(), id); !out.Retry() {
		t.Fatalf("outcome %v", out)
	}
	if pe.childDeleted() || pe.intents.status(id) == "done" {
		t.Fatal("failed start retired child or completed intent")
	}
	pe.world.startErr = nil
	if out := pe.rec.DriveOnce(context.Background(), id); !out.Finished() {
		t.Fatalf("outcome %v", out)
	}
	if !pe.childDeleted() || pe.intents.status(id) != "done" || !reflect.DeepEqual(pe.world.calls, []string{"finalize", "start", "finalize", "start", "retire:promote_recovered"}) {
		t.Fatalf("status=%s calls=%v", pe.intents.status(id), pe.world.calls)
	}
	if pe.newRuns() != 3 {
		t.Fatalf("runs=%d", pe.newRuns())
	}
}

func TestPromoteRecoveryLeavesRunningAndStoppingAlone(t *testing.T) {
	for _, state := range []string{"running", "stopping"} {
		t.Run(state, func(t *testing.T) {
			pe := newPromoteEnv(t)
			pe.stopChild()
			if err := pe.world.CreatePromotedBot(context.Background(), PromotedBot{ProjectID: "p-local", NewID: pe.newID, Name: "kid-top"}); err != nil {
				t.Fatal(err)
			}
			pe.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at,ended_at) VALUES ('live',?,?,'unknown','2026-01-01T00:00:00.000Z','2026-01-01T00:00:01.000Z')", pe.newID, state)
			pe.world.calls = nil
			id := pe.interrupted(pe.payload(""))
			if out := pe.rec.DriveOnce(context.Background(), id); !out.Finished() || !pe.childDeleted() || pe.intents.status(id) != "done" || !reflect.DeepEqual(pe.world.calls, []string{"retire:promote_recovered"}) {
				t.Fatalf("out=%v status=%s calls=%v", out, pe.intents.status(id), pe.world.calls)
			}
		})
	}
}

func TestPromoteRecoveryDoesNotWaitForPromotedBotLock(t *testing.T) {
	pe := newPromoteEnv(t)
	pe.startingWithPane(t)
	pe.exec("UPDATE runs SET state='running' WHERE id='interrupted'")
	now := time.Unix(1000, 0)
	pe.rec.now = func() time.Time { return now }
	ctx := context.Background()
	id := pe.interrupted(pe.payload(""))
	func() {
		guard, err := pe.locks.LockBot(ctx, pe.newID)
		if err != nil {
			t.Fatal(err)
		}
		defer guard.Unlock()
		for i := 0; i <= int(MaxIntentAttempts); i++ {
			pe.assertWaiting(t, id, 1, "running")
			now = now.Add(RecoveryRetryDelay(i))
		}
	}()
	out := pe.rec.DriveOnce(ctx, id)
	if !out.Finished() || pe.intents.status(id) != "done" || !pe.childDeleted() ||
		!reflect.DeepEqual(pe.world.calls, []string{"retire:promote_recovered"}) || len(pe.intents.notified) != 0 {
		t.Fatalf("out=%v status=%s calls=%v inbox=%v", out, pe.intents.status(id), pe.world.calls, pe.intents.notified)
	}
}

func TestStagingAndPreservationNeverStartStoppedChild(t *testing.T) {
	for _, step := range []string{"staging", "preserve"} {
		t.Run(step, func(t *testing.T) {
			pe := newPromoteEnv(t)
			pe.stopChild()
			id := pe.interrupted(pe.payload(""))
			pe.intents.set(id, func(i *Intent) { i.Step = &step })
			pe.world.preserveErr = errors.New("busy")
			for i := 0; i < 7; i++ {
				if !pe.rec.DriveOnce(context.Background(), id).Retry() || pe.intents.attempts(id) != 1 {
					t.Fatal(step, i)
				}
			}
			pe.world.preserveErr = nil
			pe.rec.DriveOnce(context.Background(), id)
			if pe.intents.status(id) != "abandoned" || pe.childDeleted() || pe.newRuns() != 0 || len(pe.world.calls) != 8 {
				t.Fatal(step, pe.world.calls)
			}
			for _, call := range pe.world.calls {
				if call != "preserve" {
					t.Fatal(call)
				}
			}
		})
	}
}
