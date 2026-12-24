package patrol_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/patrol"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func shadowStore(t *testing.T, seed string) *db.CoreStore {
	t.Helper()
	liveDir, ro := testdb.Fresh(t, seed)
	_ = ro.Close()
	data, err := os.ReadFile(db.Path(liveDir))
	if err != nil {
		t.Fatal(err)
	}
	shadowPath := filepath.Join(t.TempDir(), "shadow.sqlite3")
	if err := os.WriteFile(shadowPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, liveDir)
	if err != nil {
		t.Fatalf("OpenShadowRW: %v", err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func execSQL(t *testing.T, s *db.CoreStore, stmt string, args ...any) {
	t.Helper()
	if err := s.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func scalarString(t *testing.T, s *db.CoreStore, stmt string, args ...any) string {
	t.Helper()
	var out *string
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var v *string
			if err := rows.Scan(&v); err != nil {
				return err
			}
			out = v
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if out == nil {
		return "<null>"
	}
	return *out
}

func seedProject(t *testing.T, s *db.CoreStore) {
	t.Helper()
	execSQL(t, s, "INSERT OR IGNORE INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)", db.Now())
}

func seedBot(t *testing.T, s *db.CoreStore, id string) {
	t.Helper()
	seedProject(t, s)
	execSQL(t, s, "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, created_at) VALUES (?,'p',?,'claude','[]',0,1,?,?)",
		id, id, "tok-"+id, db.Now())
}

const blockSupervisorUpdateSeed = "CREATE TABLE supervisor_update_fault (id INTEGER PRIMARY KEY); CREATE TRIGGER block_supervisor_update BEFORE UPDATE ON supervisors WHEN EXISTS (SELECT 1 FROM supervisor_update_fault) BEGIN SELECT RAISE(ABORT, 'x'); END;"

type recorder struct {
	mu    sync.Mutex
	calls []string
	emits []map[string]any
}

func (r *recorder) add(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, name)
}

func (r *recorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func (r *recorder) count(name string) int {
	n := 0
	for _, c := range r.snapshot() {
		if c == name {
			n++
		}
	}
	return n
}

func (r *recorder) emitted() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]any(nil), r.emits...)
}

type fakeTurns struct {
	rec         *recorder
	startErr    error
	stopErr     error
	promptErr   error
	promptBlock bool
	onStopBot   func()
	onStartBot  func()
}

func (f *fakeTurns) StartBot(_ context.Context, _ ports.BotID) (ports.RunID, error) {
	f.rec.add("StartBot")
	if f.onStartBot != nil {
		f.onStartBot()
	}
	return "", f.startErr
}

func (f *fakeTurns) StopBot(_ context.Context, _ ports.BotID) (bool, error) {
	f.rec.add("StopBot")
	if f.onStopBot != nil {
		f.onStopBot()
	}
	return true, f.stopErr
}

func (f *fakeTurns) PromptControlPlane(ctx context.Context, _ ports.BotID, _, _ string, _ *string) (ports.PromptOut, error) {
	f.rec.add("PromptControlPlane")
	if f.promptBlock {
		<-ctx.Done()
		return ports.PromptOut{}, ctx.Err()
	}
	return ports.PromptOut{}, f.promptErr
}

type fakeController struct{ rec *recorder }

func (f *fakeController) ApplyQuotaPolicy(context.Context) (bool, error) {
	f.rec.add("ApplyQuotaPolicy")
	return false, nil
}

func (f *fakeController) Reconcile(context.Context) { f.rec.add("Reconcile") }

func (f *fakeController) Dispatch(context.Context, string) { f.rec.add("Dispatch") }

type fakeJudge struct{ rec *recorder }

func (f *fakeJudge) ScheduleAssignment(context.Context, string) error {
	f.rec.add("ScheduleAssignment")
	return nil
}

type harness struct {
	s     *db.CoreStore
	rec   *recorder
	turns *fakeTurns
	svc   *patrol.Service
	lock  *controller.OpLock
}

func newHarness(t *testing.T, configured bool) *harness {
	t.Helper()
	return newSeededHarness(t, configured, "")
}

func newSeededHarness(t *testing.T, configured bool, seed string) *harness {
	t.Helper()
	ctx := context.Background()
	s := shadowStore(t, seed)
	if _, err := store.GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	if configured {
		seedBot(t, s, "mgr")
		execSQL(t, s, "UPDATE supervisors SET bot_id='mgr', generation=1, status_detail='before'")
	}
	rec := &recorder{}
	h := &harness{s: s, rec: rec, turns: &fakeTurns{rec: rec}, lock: controller.NewOpLock()}
	svc, err := patrol.New(patrol.Deps{
		Store:      s,
		Lock:       h.lock,
		Turns:      h.turns,
		Controller: &fakeController{rec: rec},
		Judge:      &fakeJudge{rec: rec},
		Emit: func(kind string, payload map[string]any) {
			rec.add("Emit:" + kind)
			rec.mu.Lock()
			defer rec.mu.Unlock()
			rec.emits = append(rec.emits, payload)
		},
		SpawnController: func(generation int64) {
			rec.add(fmt.Sprintf("SpawnController(%d)", generation))
		},
		Faults:        func(store.Role) *string { return nil },
		Deploy:        &patrol.Deploy{},
		HostConnected: func(context.Context, string) (bool, error) { return true, nil },
		Lamp:          func(context.Context, string, *db.Run) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	h.svc = svc
	return h
}

func (h *harness) insertRun(t *testing.T, state string) {
	t.Helper()
	execSQL(t, h.s, "INSERT INTO runs (id, bot_id, state, started_at) VALUES ('run-1','mgr',?,?)", state, db.Now())
}

func (h *harness) desired(t *testing.T) string {
	t.Helper()
	return scalarString(t, h.s, "SELECT desired_running FROM supervisors")
}

func (h *harness) detail(t *testing.T) string {
	t.Helper()
	return scalarString(t, h.s, "SELECT status_detail FROM supervisors")
}

func asLc(t *testing.T, err error, kind ports.LcErrorKind) *ports.LcError {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("error %v (%T) is not an *ports.LcError", err, err)
	}
	if lc.Kind != kind {
		t.Fatalf("kind = %q, want %q (error: %v)", lc.Kind, kind, err)
	}
	return lc
}

func assertCalls(t *testing.T, rec *recorder, want ...string) {
	t.Helper()
	got := rec.snapshot()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v", got, want)
	}
}

func TestStartManagerRefusesWhileThePreviousRunIsStillStopping(t *testing.T) {
	h := newHarness(t, true)
	h.insertRun(t, "stopping")

	err := h.svc.StartManager(context.Background(), nil)

	lc := asLc(t, err, ports.LcConflict)
	if lc.Body["reason"] != "run_stopping" || lc.Body["run_id"] != "run-1" || lc.Body["retryable"] != true {
		t.Fatalf("body = %v, want reason=run_stopping run_id=run-1 retryable=true", lc.Body)
	}
	if got := h.detail(t); got != "before" {
		t.Fatalf("status_detail = %q, want before", got)
	}
	assertCalls(t, h.rec)
}

func TestStartManagerStartsTheBotThenPromptsSpawnsReconcilesAndEmitsWhenNoRunExists(t *testing.T) {
	h := newHarness(t, true)

	if err := h.svc.StartManager(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	assertCalls(t, h.rec, "StartBot", "PromptControlPlane", "SpawnController(1)", "Reconcile", "Emit:supervisor_changed")
	emits := h.rec.emitted()
	if len(emits) != 1 || emits[0]["started"] != true {
		t.Fatalf("emits = %v, want one {started:true}", emits)
	}
}

func TestStartManagerDoesNotStartTheBotAgainWhenARunIsAlreadyRunning(t *testing.T) {
	h := newHarness(t, true)
	h.insertRun(t, "running")

	if err := h.svc.StartManager(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	assertCalls(t, h.rec, "PromptControlPlane", "SpawnController(1)", "Reconcile", "Emit:supervisor_changed")
	if n := h.rec.count("StartBot"); n != 0 {
		t.Fatalf("StartBot called %d times, want 0", n)
	}
}

func TestStartManagerKeepsGoingWhenTheBootstrapPromptFails(t *testing.T) {
	h := newHarness(t, true)
	h.turns.promptErr = errors.New("prompt failed")

	if err := h.svc.StartManager(context.Background(), nil); err != nil {
		t.Fatalf("StartManager = %v, want nil", err)
	}

	assertCalls(t, h.rec, "StartBot", "PromptControlPlane", "SpawnController(1)", "Reconcile", "Emit:supervisor_changed")
}

func TestStartManagerReturnsTheStartBotErrorUntouchedAndDoesNothingAfterIt(t *testing.T) {
	h := newHarness(t, true)
	boom := errors.New("start boom")
	h.turns.startErr = boom

	err := h.svc.StartManager(context.Background(), nil)

	if err != boom {
		t.Fatalf("error = %v, want the StartBot error itself", err)
	}
	assertCalls(t, h.rec, "StartBot")
}

func TestStartRequestedKeepsDesiredRunningOnWhenStartBotFails(t *testing.T) {
	h := newHarness(t, true)
	execSQL(t, h.s, "UPDATE supervisors SET desired_running=0")
	boom := errors.New("start boom")
	h.turns.startErr = boom

	err := h.svc.StartRequested(context.Background())

	if err != boom {
		t.Fatalf("error = %v, want the StartBot error itself", err)
	}
	if got := h.desired(t); got != "1" {
		t.Fatalf("desired_running = %q, want 1", got)
	}
	assertCalls(t, h.rec, "ApplyQuotaPolicy", "StartBot")
}

func TestStartAndStopRequestedRefuseWhenNoManagerIsConfigured(t *testing.T) {
	for _, name := range []string{"the supervisor has no bot_id", "the manager bot was deleted"} {
		for _, op := range []string{"start", "stop"} {
			t.Run(name+" "+op, func(t *testing.T) {
				h := newHarness(t, name == "the manager bot was deleted")
				if name == "the manager bot was deleted" {
					execSQL(t, h.s, "UPDATE bots SET deleted_at=? WHERE id='mgr'", db.Now())
				}
				execSQL(t, h.s, "UPDATE supervisors SET desired_running=1")

				var err error
				if op == "start" {
					err = h.svc.StartRequested(context.Background())
				} else {
					err = h.svc.StopRequested(context.Background())
				}

				lc := asLc(t, err, ports.LcConflict)
				if lc.Body["reason"] != "not_configured" {
					t.Fatalf("body = %v, want reason=not_configured", lc.Body)
				}
				if got := h.desired(t); got != "1" {
					t.Fatalf("desired_running = %q, want unchanged 1", got)
				}
				for _, c := range []string{"StartBot", "StopBot", "PromptControlPlane"} {
					if n := h.rec.count(c); n != 0 {
						t.Fatalf("%s called %d times, want 0", c, n)
					}
				}
			})
		}
	}
}

func TestStartAndStopRequestedFailWithoutTouchingTheBotWhenTheIntentCannotBePersisted(t *testing.T) {
	for _, op := range []string{"start", "stop"} {
		t.Run(op, func(t *testing.T) {
			h := newSeededHarness(t, true, blockSupervisorUpdateSeed)
			execSQL(t, h.s, "INSERT INTO supervisor_update_fault (id) VALUES (1)")

			var err error
			if op == "start" {
				err = h.svc.StartRequested(context.Background())
			} else {
				err = h.svc.StopRequested(context.Background())
			}

			if err == nil || !strings.Contains(err.Error(), "could not persist desired_running (nothing was started or stopped)") {
				t.Fatalf("error = %v, want could-not-persist", err)
			}
			if h.rec.count("StartBot") != 0 || h.rec.count("StopBot") != 0 {
				t.Fatalf("calls = %v, want no StartBot or StopBot", h.rec.snapshot())
			}
		})
	}
}

func TestStopRequestedPersistsDesiredRunningOffBeforeStoppingTheBotThenEmits(t *testing.T) {
	h := newHarness(t, true)
	execSQL(t, h.s, "UPDATE supervisors SET desired_running=1")
	h.turns.onStopBot = func() {
		if got := h.desired(t); got != "0" {
			t.Errorf("desired_running at StopBot = %q, want 0", got)
		}
	}

	if err := h.svc.StopRequested(context.Background()); err != nil {
		t.Fatal(err)
	}

	assertCalls(t, h.rec, "StopBot", "Emit:supervisor_changed")
	emits := h.rec.emitted()
	if len(emits) != 1 || emits[0]["stopped"] != true {
		t.Fatalf("emits = %v, want one {stopped:true}", emits)
	}
}

func TestStopRequestedReturnsTheStopBotErrorWithoutEmittingAndKeepsDesiredRunningOff(t *testing.T) {
	h := newHarness(t, true)
	execSQL(t, h.s, "UPDATE supervisors SET desired_running=1")
	boom := errors.New("stop boom")
	h.turns.stopErr = boom

	err := h.svc.StopRequested(context.Background())

	if err != boom {
		t.Fatalf("error = %v, want the StopBot error itself", err)
	}
	if got := h.desired(t); got != "0" {
		t.Fatalf("desired_running = %q, want 0", got)
	}
	assertCalls(t, h.rec, "StopBot")
}

func assignHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, true)
	seedBot(t, h.s, "tgt")
	seedBot(t, h.s, "tgt2")
	return h
}

func baseAssign() patrol.AssignRequest {
	return patrol.AssignRequest{TargetBotID: "tgt", Text: "do the thing", ClientRequestID: "crid-1", Ownership: []string{"a/x", "b/y"}}
}

func (h *harness) assignmentRows(t *testing.T) string {
	t.Helper()
	return scalarString(t, h.s, "SELECT count(*) FROM supervisor_assignments")
}

func TestAssignDispatchesTheSameClientRequestOnlyOnce(t *testing.T) {
	h := assignHarness(t)
	ctx := context.Background()

	first, err := h.svc.Assign(ctx, baseAssign())
	if err != nil {
		t.Fatal(err)
	}
	second, err := h.svc.Assign(ctx, baseAssign())
	if err != nil {
		t.Fatal(err)
	}

	if first["id"] == nil || first["id"] != second["id"] {
		t.Fatalf("ids = %v and %v, want the same id", first["id"], second["id"])
	}
	if got := h.assignmentRows(t); got != "1" {
		t.Fatalf("supervisor_assignments rows = %s, want 1", got)
	}
	if h.rec.count("Dispatch") != 1 || h.rec.count("ScheduleAssignment") != 1 {
		t.Fatalf("calls = %v, want one Dispatch and one ScheduleAssignment", h.rec.snapshot())
	}
}

func TestAssignRacingCallsWithTheSameClientRequestCreateOneAssignment(t *testing.T) {
	h := assignHarness(t)
	ctx := context.Background()
	start := make(chan struct{})
	ids := make([]any, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			out, err := h.svc.Assign(ctx, baseAssign())
			errs[i] = err
			if out != nil {
				ids[i] = out["id"]
			}
		}()
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
	}
	if ids[0] == nil || ids[0] != ids[1] {
		t.Fatalf("ids = %v, want the same id", ids)
	}
	if got := h.assignmentRows(t); got != "1" {
		t.Fatalf("supervisor_assignments rows = %s, want 1", got)
	}
	if n := h.rec.count("Dispatch"); n != 1 {
		t.Fatalf("Dispatch called %d times, want 1", n)
	}
}

func TestAssignReturnsWhenItsContextIsCancelledWhileWaitingForTheOperationLock(t *testing.T) {
	h := assignHarness(t)
	ctx := context.Background()
	release, err := h.lock.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := h.svc.Assign(cctx, baseAssign())
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled Assign error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Assign kept waiting for the operation lock after its context was cancelled")
	}
	if got := h.assignmentRows(t); got != "0" {
		t.Fatalf("supervisor_assignments rows = %s, want 0", got)
	}
	release()
	first, err := h.svc.Assign(ctx, baseAssign())
	if err != nil {
		t.Fatal(err)
	}
	second, err := h.svc.Assign(ctx, baseAssign())
	if err != nil {
		t.Fatal(err)
	}
	if first["id"] == nil || first["id"] != second["id"] {
		t.Fatalf("ids = %v and %v, want the same id", first["id"], second["id"])
	}
	if got := h.assignmentRows(t); got != "1" {
		t.Fatalf("supervisor_assignments rows = %s, want 1", got)
	}
}

func TestStartManagerSpawnsControllerWhenBootstrapPromptHangs(t *testing.T) {
	ctx := context.Background()
	s := shadowStore(t, "")
	if _, err := store.GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	seedBot(t, s, "mgr")
	execSQL(t, s, "UPDATE supervisors SET bot_id='mgr', generation=1, status_detail='before'")
	rec := &recorder{}
	svc, err := patrol.New(patrol.Deps{
		Store:      s,
		Lock:       controller.NewOpLock(),
		Turns:      &fakeTurns{rec: rec, promptBlock: true},
		Controller: &fakeController{rec: rec},
		Judge:      &fakeJudge{rec: rec},
		Emit: func(kind string, payload map[string]any) {
			rec.add("Emit:" + kind)
		},
		SpawnController: func(generation int64) {
			rec.add(fmt.Sprintf("SpawnController(%d)", generation))
		},
		Faults:        func(store.Role) *string { return nil },
		Deploy:        &patrol.Deploy{},
		HostConnected: func(context.Context, string) (bool, error) { return true, nil },
		Lamp:          func(context.Context, string, *db.Run) (string, error) { return "", nil },
		StartTimeout:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := svc.StartManager(ctx, nil); err != nil {
		t.Fatalf("StartManager: %v", err)
	}
	if time.Since(started) > 5*time.Second {
		t.Fatal("StartManager did not return promptly after the bootstrap prompt deadline")
	}
	if rec.count("SpawnController(1)") != 1 {
		t.Fatalf("calls = %v, want SpawnController(1)", rec.snapshot())
	}
}

func TestAssignRejectsAReusedClientRequestIDWithDifferentContent(t *testing.T) {
	patrolRole := store.RolePatrol
	cases := []struct {
		name   string
		change func(r *patrol.AssignRequest)
		reason string
		field  string
	}{
		{"another target bot", func(r *patrol.AssignRequest) { r.TargetBotID = "tgt2" }, "client_request_id already used for another bot", ""},
		{"different text", func(r *patrol.AssignRequest) { r.Text = "do another thing" }, "text_mismatch", ""},
		{"different expects_review", func(r *patrol.AssignRequest) { r.ExpectsReview = true }, "assignment_request_mismatch", "expects_review"},
		{"different ownership", func(r *patrol.AssignRequest) { r.Ownership = []string{"a/x"} }, "assignment_request_mismatch", "ownership"},
		{"different review_role", func(r *patrol.AssignRequest) { r.ReviewRole = &patrolRole }, "assignment_request_mismatch", "review_role"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := assignHarness(t)
			ctx := context.Background()
			if _, err := h.svc.Assign(ctx, baseAssign()); err != nil {
				t.Fatal(err)
			}
			req := baseAssign()
			c.change(&req)

			_, err := h.svc.Assign(ctx, req)

			lc := asLc(t, err, ports.LcConflict)
			if lc.Body["reason"] != c.reason {
				t.Fatalf("reason = %v, want %q", lc.Body["reason"], c.reason)
			}
			if c.field != "" && lc.Body["field"] != c.field {
				t.Fatalf("field = %v, want %q", lc.Body["field"], c.field)
			}
			if got := h.assignmentRows(t); got != "1" {
				t.Fatalf("supervisor_assignments rows = %s, want 1", got)
			}
			if n := h.rec.count("Dispatch"); n != 1 {
				t.Fatalf("Dispatch called %d times, want only the first one", n)
			}
		})
	}
}

func TestAssignTreatsOwnershipInADifferentOrderAsTheSameRequest(t *testing.T) {
	h := assignHarness(t)
	ctx := context.Background()
	first, err := h.svc.Assign(ctx, baseAssign())
	if err != nil {
		t.Fatal(err)
	}
	reordered := baseAssign()
	reordered.Ownership = []string{"b/y", "a/x"}

	second, err := h.svc.Assign(ctx, reordered)

	if err != nil {
		t.Fatal(err)
	}
	if first["id"] != second["id"] {
		t.Fatalf("ids = %v and %v, want the same id", first["id"], second["id"])
	}
	if got := h.assignmentRows(t); got != "1" {
		t.Fatalf("supervisor_assignments rows = %s, want 1", got)
	}
}

func TestAssignRefusesInvalidRequestsWithoutCreatingOrDispatchingAnything(t *testing.T) {
	cases := []struct {
		name   string
		change func(r *patrol.AssignRequest)
		kind   ports.LcErrorKind
	}{
		{"a blank client_request_id", func(r *patrol.AssignRequest) { r.ClientRequestID = "  \t" }, ports.LcBad},
		{"a blank text", func(r *patrol.AssignRequest) { r.Text = " \n " }, ports.LcBad},
		{"a text one character over the limit", func(r *patrol.AssignRequest) {
			r.Text = strings.Repeat("字", delivery.MaxProvableChars+1)
		}, ports.LcUnprocessable},
		{"a target bot that does not exist", func(r *patrol.AssignRequest) { r.TargetBotID = "nope" }, ports.LcNotFound},
		{"a target bot that was deleted", func(r *patrol.AssignRequest) { r.TargetBotID = "gone" }, ports.LcNotFound},
		{"an ack to a target that is not an AGM role", func(r *patrol.AssignRequest) { r.Ack = true }, ports.LcBad},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := assignHarness(t)
			seedBot(t, h.s, "gone")
			execSQL(t, h.s, "UPDATE bots SET deleted_at=? WHERE id='gone'", db.Now())
			req := baseAssign()
			c.change(&req)

			_, err := h.svc.Assign(context.Background(), req)

			lc := asLc(t, err, c.kind)
			if c.kind == ports.LcUnprocessable && lc.Body["error"] != "text_too_long" {
				t.Fatalf("body = %v, want error=text_too_long", lc.Body)
			}
			if got := h.assignmentRows(t); got != "0" {
				t.Fatalf("supervisor_assignments rows = %s, want 0", got)
			}
			if n := h.rec.count("Dispatch"); n != 0 {
				t.Fatalf("Dispatch called %d times, want 0", n)
			}
		})
	}
}

func TestAssignAcceptsATextExactlyAtTheLimitCountingCharactersNotBytes(t *testing.T) {
	h := assignHarness(t)
	req := baseAssign()
	req.Text = strings.Repeat("字", delivery.MaxProvableChars)

	if _, err := h.svc.Assign(context.Background(), req); err != nil {
		t.Fatalf("Assign = %v, want the text accepted", err)
	}

	if got := h.assignmentRows(t); got != "1" {
		t.Fatalf("supervisor_assignments rows = %s, want 1", got)
	}
	if n := h.rec.count("Dispatch"); n != 1 {
		t.Fatalf("Dispatch called %d times, want 1", n)
	}
}

func TestSanitizedStateKeepsInboxIntegersFromDB(t *testing.T) {
	ctx := t.Context()
	h := newHarness(t, false)
	const want = `{"counts":[24644474,9007199254740993]}`
	payload := map[string]any{"counts": []any{int64(24644474), int64(9007199254740993)}}
	id, inserted, err := supervisorinbox.PushInbox(ctx, h.s, "fixture", "health_changed", nil, nil, nil, payload)
	if err != nil || !inserted {
		t.Fatalf("seed inbox: inserted=%v err=%v", inserted, err)
	}
	if raw := scalarString(t, h.s, "SELECT payload_json FROM supervisor_inbox WHERE id=?", id); raw != want {
		t.Fatalf("stored payload = %s, want %s", raw, want)
	}
	state, err := h.svc.SanitizedState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pending, ok := state["pending_inbox"].([]any)
	if !ok || len(pending) != 1 {
		t.Fatalf("pending inbox = %#v", state["pending_inbox"])
	}
	event, ok := pending[0].(map[string]any)
	if !ok || event["id"] != id {
		t.Fatalf("pending event = %#v, want id %s", pending[0], id)
	}
	raw, err := serdejson.MarshalSorted(event["payload"])
	if err != nil || string(raw) != want {
		t.Fatalf("projected payload = %s (%v), want %s", raw, err, want)
	}
}

func TestX2SanitizedStateRejectsUndecodableBot(t *testing.T) {
	ctx := t.Context()
	h := newHarness(t, false)
	seedBot(t, h.s, "bot-ok")
	seedBot(t, h.s, "bot-bad")
	state, err := h.svc.SanitizedState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bots, ok := state["bots"].([]any); !ok || len(bots) != 2 {
		t.Fatalf("before corruption, got bots %#v", state["bots"])
	}

	execSQL(t, h.s, "UPDATE bots SET name=CAST(X'FF' AS TEXT) WHERE id='bot-bad'")
	state, err = h.svc.SanitizedState(ctx)
	var lc *ports.LcError
	if state != nil || !errors.Is(err, db.ErrColumnDecode) || !errors.As(err, &lc) || lc.Kind != ports.LcUpstream {
		t.Fatalf("got state %v and error %v, want no state and an upstream column decode error", state, err)
	}
}
