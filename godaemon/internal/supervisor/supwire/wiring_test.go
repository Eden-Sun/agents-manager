package supwire

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/supapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func TestBuildRefusesAMissingDependencyAndNamesIt(t *testing.T) {
	e := newEnv(t)
	cfg := e.cfg
	cfg.Locks, cfg.TurnBus, cfg.Supervisor, cfg.EmbeddedCLI = nil, nil, nil, ""
	_, err := Build(cfg)
	if !errors.Is(err, ErrMissingConfig) {
		t.Fatalf("Build = %v", err)
	}
	for _, name := range []string{"Locks", "TurnBus", "Supervisor", "EmbeddedCLI"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not name %s: %v", name, err)
		}
	}
}

func TestEveryAPIRuntimeFieldAndSupervisorPortIsWired(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	rt := w.APIRuntime()
	v := reflect.ValueOf(rt)
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		k := f.Kind()
		if (k == reflect.Interface || k == reflect.Pointer || k == reflect.Func || k == reflect.Map) && f.IsNil() {
			t.Errorf("supapi.Runtime.%s is nil", v.Type().Field(i).Name)
		}
	}
	set := e.host.RuntimeSet()
	set.Maintenance, set.SupervisorTurnOps, set.SupervisorQuotaOps, set.JudgeOps, set.HostProbes = nil, nil, nil, nil, nil
	set.LocalAccountView, set.IncidentState, set.BotLamp, set.ControllerRuntime, set.CandidateSwitch = nil, nil, nil, nil, nil
	w.AssignPorts(set)
	if err := set.Validate(); err != nil {
		t.Fatalf("RuntimeSet with the supervisor ports assigned: %v", err)
	}
	if _, ok := set.Maintenance.(Window); !ok {
		t.Fatalf("Maintenance port = %T, want the real window reader", set.Maintenance)
	}
	if _, ok := w.FailureInbox().(intents.SupervisorInbox); !ok {
		t.Fatalf("FailureInbox = %T", w.FailureInbox())
	}
}

func TestTheLoopAndRecoveryNamesAreStable(t *testing.T) {
	w := newEnv(t).build()
	var names []string
	for _, l := range w.Loops() {
		names = append(names, l.Name)
	}
	if !slices.Equal(names, []string{"supervisor-health", "supervisor-runtime"}) {
		t.Fatalf("loops = %v", names)
	}
	steps := w.Recover()
	if len(steps) != 2 || steps[0].Order != 190 || steps[1].Order != 200 {
		t.Fatalf("recover steps = %+v", steps)
	}
}

func TestTurnsReachThePromptOrchestratorAndFailClosedWhenUnwired(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	from := "bot-a"
	out, err := w.Turns.PromptRelayedQueueable(e.ctx, "bot-b", "hello", "crid-1", &from, ports.QueueClass("assignment"))
	if err != nil || out.TurnID != "t-queueable" {
		t.Fatalf("PromptRelayedQueueable = %+v, %v", out, err)
	}
	got := e.log.of("PromptRelayedQueueable")
	if len(got) != 1 || got[0].Args[0] != "bot-b" || got[0].Args[1] != "hello" || got[0].Args[2] != "crid-1" || got[0].Args[4] != ports.QueueClass("assignment") {
		t.Fatalf("orchestrator saw %+v", got)
	}
	if out, err := w.Turns.PromptRelayed(e.ctx, "bot-b", "note", "crid-2", []string{"att"}, nil); err != nil || out.TurnID != "t-relayed" {
		t.Fatalf("PromptRelayed = %+v, %v", out, err)
	}
	if ok, err := w.Turns.RevokeQueuedTurn(e.ctx, "turn-1", "why"); err != nil || !ok || len(e.log.of("RevokeQueuedTurn")) != 1 {
		t.Fatalf("RevokeQueuedTurn = %v, %v", ok, err)
	}
	w.Turns.ScheduleFlushRetry("bot-b", 3*time.Second)
	if got := e.log.of("ScheduleFlushRetry"); len(got) != 1 || got[0].Args[1] != 3*time.Second {
		t.Fatalf("ScheduleFlushRetry saw %+v", got)
	}

	bare := NewTurns(Sources{Store: e.store})
	_, err = bare.PromptRelayedQueueable(e.ctx, "bot-b", "hello", "crid-1", nil, "")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUnavailable {
		t.Fatalf("an unwired orchestrator must be unavailable, got %v", err)
	}
	if _, err := bare.RevokeQueuedTurn(e.ctx, "turn-1", "why"); !errors.Is(err, ErrUnwired) {
		t.Fatalf("an unwired queue must fail, got %v", err)
	}
	if _, err := bare.StartBot(e.ctx, "bot-b"); err == nil {
		t.Fatal("an unwired starter reported success")
	}
}

func TestBlockingQuotaHitLoadsTheBotFromTheShadowDBAndAsksTheQueue(t *testing.T) {
	e := newEnv(t)
	e.bot("bot-q")
	until := "2026-12-31T00:00:00.000Z"
	e.queue.hit = &qm.LimitHit{Message: "limit", Until: &until, At: "2026-12-10T00:00:00.000Z"}
	w := e.build()
	hit, err := w.Turns.BlockingQuotaHit(e.ctx, "bot-q", "turn-9")
	if err != nil || hit == nil || hit.Message != "limit" {
		t.Fatalf("BlockingQuotaHit = %+v, %v", hit, err)
	}
	got := e.log.of("BlockingHit")
	if len(got) != 1 || got[0].Args[0] != "bot-q" || got[0].Args[1] != "claude" || got[0].Args[2] != "turn-9" {
		t.Fatalf("queue saw %+v", got)
	}
	if hit, err := w.Turns.BlockingQuotaHit(e.ctx, "no-such-bot", "turn-9"); err != nil || hit != nil {
		t.Fatalf("a missing bot = %+v, %v", hit, err)
	}
	port := NewPortTurnOps(w.Turns)
	ph, err := port.BlockingQuotaHit(e.ctx, "bot-q", "turn-9")
	if err != nil || ph == nil || ph.Until == nil || *ph.Until != until {
		t.Fatalf("port BlockingQuotaHit = %+v, %v", ph, err)
	}
}

func TestStartAndStopUnderTheBotLockNeedAHeldGuard(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	guard, err := e.host.BotLock.LockBot(e.ctx, "bot-l")
	if err != nil {
		t.Fatal(err)
	}
	run, err := w.Turns.StartBotLockedWith(e.ctx, guard, ports.StartOpts{ResumeNative: true})
	if err != nil || run != "run-locked" {
		t.Fatalf("StartBotLockedWith = %q, %v", run, err)
	}
	got := e.log.of("StartBotLockedWith")
	if len(got) != 1 || got[0].Args[0] != "bot-l" || !got[0].Args[1].(ports.StartOpts).ResumeNative {
		t.Fatalf("starter saw %+v", got)
	}
	if ok, err := w.Turns.StopBotLockedIfIdle(e.ctx, guard); err != nil || !ok {
		t.Fatalf("StopBotLockedIfIdle = %v, %v", ok, err)
	}
	guard.Unlock()
	if _, err := w.Turns.StartBotLockedWith(e.ctx, guard, ports.StartOpts{}); !errors.Is(err, ErrLockNotHeld) {
		t.Fatalf("a released guard must be refused, got %v", err)
	}
	if _, err := w.Turns.StopBotLockedIfIdle(e.ctx, nil); !errors.Is(err, ErrLockNotHeld) {
		t.Fatalf("a nil guard must be refused, got %v", err)
	}
	if len(e.log.of("StartBotLockedWith")) != 1 {
		t.Fatal("the starter was called without the lock")
	}
}

func TestInsertMessageCarriesEveryFieldAndReturnsTheStoredRow(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	turn, snap := "turn-1", "screen"
	rec, err := w.Turns.InsertMessage(e.ctx, "conv-1", &turn, "system", "text", "daemon", true, &snap)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ID != "m1" || rec.ConversationID != "conv-1" || rec.TurnID == nil || *rec.TurnID != turn || !rec.Incomplete || rec.Snapshot == nil || *rec.Snapshot != snap {
		t.Fatalf("record = %+v", rec)
	}
	got := e.log.of("Insert")
	if len(got) != 1 {
		t.Fatalf("messages saw %+v", got)
	}
	back := messageRow(rec)
	if back.ID != "m1" || back.Incomplete != 1 || back.TerminalSnapshot == nil {
		t.Fatalf("round trip = %+v", back)
	}
}

func TestTheQuotaAdapterReadsTheStoreAndTheBotServices(t *testing.T) {
	e := newEnv(t)
	e.bot("bot-q")
	future := e.host.Clock.Now().Add(2 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	later := e.host.Clock.Now().Add(5 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	identity := "cc0"
	key := qm.QuotaKey("local", qm.QuotaBaseForHost(fakeIdentities{}, "local", "claude", &identity))
	e.quotas.quotas[key] = qm.Quota{FiveHour: &qm.Window{UsedPct: 90, ResetsAt: &future}, SevenDay: &qm.Window{UsedPct: 10, ResetsAt: &later}, UpdatedAt: "now", Source: "test"}
	e.quotas.stale[key] = true
	w := e.build()

	next, err := w.Quota.NextResetForBot(e.ctx, "bot-q")
	if err != nil || next == nil || *next != future {
		t.Fatalf("NextResetForBot = %v, %v, want %s", next, err, future)
	}
	reading, err := w.Quota.QuotaReading(e.ctx, key)
	if err != nil || reading == nil || reading.FiveHour.UsedPct != 90 {
		t.Fatalf("QuotaReading = %+v, %v", reading, err)
	}
	if missing, err := w.Quota.QuotaReading(e.ctx, "nope"); err != nil || missing != nil {
		t.Fatalf("a missing key = %+v, %v", missing, err)
	}
	if !w.Quota.QuotaStale(key) || w.Quota.QuotaStale("fresh") {
		t.Fatal("QuotaStale does not follow the store")
	}
	if ok, err := w.Quota.SeedLimitHit(e.ctx, "local", "claude", future, "hit", nil); err != nil || !ok || len(e.log.of("SeedLimitHit")) != 1 {
		t.Fatalf("SeedLimitHit = %v, %v", ok, err)
	}
	if id, err := w.Quota.BillingIdentity(e.ctx, "bot-q"); err != nil || id == nil || *id != "cc0" {
		t.Fatalf("BillingIdentity = %v, %v", id, err)
	}
	if cleared, err := w.Quota.LimitClearedSince(e.ctx, "bot-q", time.Unix(5, 0)); err != nil || !cleared {
		t.Fatalf("LimitClearedSince = %v, %v", cleared, err)
	}
	e.queue.held["bot-q"] = true
	if !w.Quota.QuotaRecentlyHeld("bot-q") || w.Quota.QuotaRecentlyHeld("other") {
		t.Fatal("QuotaRecentlyHeld does not follow the queue")
	}
	if _, err := w.Quota.TryLimitHitForBot(e.ctx, "gone"); err == nil {
		t.Fatal("a missing bot must not read as no limit")
	}
	port := NewPortQuotaOps(w.Quota)
	snap, err := port.QuotaReading(e.ctx, key)
	if err != nil || snap == nil || snap.FiveHour == nil || snap.FiveHour.UsedPct != 90 || snap.Source != "test" {
		t.Fatalf("port QuotaReading = %+v, %v", snap, err)
	}
	if _, err := port.QuotaSnapshot(e.ctx); !errors.Is(err, ErrUnwired) {
		t.Fatalf("QuotaSnapshot = %v", err)
	}
}

func TestTheJudgeAndProbeAdaptersReachTheirSources(t *testing.T) {
	e := newEnv(t)
	e.bot("bot-s")
	e.exec("INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('bot-s','trusted','/tmp/ws', ?)", db.Now())
	w := e.build()
	result := "done"
	if err := w.Judge.ShadowSettled(e.ctx, "a-1", "bot-s", nil, "completed", &result); err != nil {
		t.Fatal(err)
	}
	if err := w.Judge.StuckSweep(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.Judge.ScheduleAssignment(e.ctx, "a-2"); err != nil {
		t.Fatal(err)
	}
	if len(e.log.of("ScheduleReport")) != 1 || len(e.log.of("StuckSweep")) != 1 || len(e.log.of("ScheduleAssignment")) != 1 {
		t.Fatalf("judge hooks saw %+v", e.log.all)
	}
	if err := NewJudge(Sources{}).StuckSweep(e.ctx); !errors.Is(err, ErrUnwired) {
		t.Fatalf("an unwired judge = %v", err)
	}
	if dump, err := w.Probes.ProcessDump(e.ctx, "h1"); err != nil || dump != "dump of h1" {
		t.Fatalf("ProcessDump = %q, %v", dump, err)
	}
	if share, err := w.Probes.IsShareBot(e.ctx, "bot-s"); err != nil || !share {
		t.Fatalf("IsShareBot = %v, %v", share, err)
	}
	if n, ok := w.Account.BackgroundJobsKnown("run-bg"); !ok || n != 2 {
		t.Fatalf("BackgroundJobsKnown = %d, %v", n, ok)
	}
	if d, ok := w.Account.BackgroundJobsDuration("run-bg"); !ok || d.OldestUnixSecs != 10 || d.ElapsedSecs != 20 || !d.HasRunning {
		t.Fatalf("BackgroundJobsDuration = %+v, %v", d, ok)
	}
	if _, ok := w.Account.BackgroundJobsKnown("other"); ok {
		t.Fatal("an unknown run is known")
	}
}

func TestWhatIsNotPortedNeverReportsSuccess(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	rt := w.APIRuntime()
	if got, err := rt.Status.StatusJSON(e.ctx); err != nil || got == nil {
		t.Errorf("StatusJSON = %v, %v, want the wired patrol status", got, err)
	}
	lcErr := func(name string, err error) *ports.LcError {
		t.Helper()
		var lc *ports.LcError
		if !errors.As(err, &lc) {
			t.Fatalf("%s = %v, want an LcError", name, err)
		}
		return lc
	}
	_, err := rt.Status.SanitizedState(e.ctx)
	if lc := lcErr("SanitizedState", err); lc.Kind != ports.LcUnavailable || !strings.Contains(lc.Message, "host connections") {
		t.Errorf("SanitizedState = %+v, want unavailable host connections", lc)
	}
	_, err = rt.Status.HealthSnapshot(e.ctx)
	if lc := lcErr("HealthSnapshot", err); lc.Kind != ports.LcUnavailable || !strings.Contains(lc.Message, "daemon connection") {
		t.Errorf("HealthSnapshot = %+v, want unavailable daemon connection", lc)
	}
	for name, err := range map[string]error{"StartRequested": rt.Controller.StartRequested(e.ctx), "StopRequested": rt.Controller.StopRequested(e.ctx)} {
		if lc := lcErr(name, err); lc.Kind != ports.LcConflict || lc.Body["reason"] != "not_configured" {
			t.Errorf("%s = %+v, want conflict not_configured", name, lc)
		}
	}
	_, err = rt.Controller.Assign(e.ctx, supapi.AssignRequest{})
	if lc := lcErr("Assign", err); lc.Kind != ports.LcBad || lc.Message != "client_request_id must not be empty" {
		t.Errorf("Assign = %+v, want bad client_request_id", lc)
	}
	if lc := lcErr("CheckAssignable", rt.Controller.CheckAssignable(e.ctx, "bot")); lc.Kind != ports.LcNotFound || lc.Message != "bot" {
		t.Errorf("CheckAssignable = %+v, want not found bot", lc)
	}

	if _, err := w.Probes.DeployBehind(e.ctx); !errors.Is(err, ErrNotPorted) {
		t.Errorf("DeployBehind = %v", err)
	}
	if _, _, err := w.Probes.ReleaseTriageHealthProbe(e.ctx); !errors.Is(err, ErrNotPorted) {
		t.Errorf("ReleaseTriageHealthProbe = %v", err)
	}
	if _, err := w.Probes.DueActionsSnapshot(e.ctx); !errors.Is(err, ErrNotPorted) {
		t.Errorf("DueActionsSnapshot = %v", err)
	}
	if err := w.Probes.PrimaryKeepWarmTick(e.ctx); !errors.Is(err, ErrNotPorted) {
		t.Errorf("PrimaryKeepWarmTick = %v", err)
	}
	if _, err := NewBotLamp(Sources{}).BotLamp(e.ctx, "bot", nil); err == nil {
		t.Errorf("BotLamp = %v", err)
	}
	if err := w.Segments.CoalescePatrol(e.ctx); err != nil {
		t.Errorf("CoalescePatrol = %v", err)
	}
	sp := w.Switch.Ports
	if err := sp.StartManager(e.ctx, "note"); err == nil {
		t.Error("StartManager reported success")
	}
	if err := sp.RecordModel(e.ctx, "bot", "fable", "high"); !errors.Is(err, ErrUnwired) {
		t.Errorf("RecordModel = %v", err)
	}
	if sp.ApplyLiveSetting(e.ctx, "bot", []string{"model"}) {
		t.Error("ApplyLiveSetting reported it applied")
	}
}

func TestSetupWritesThroughTheLocalFSAndCutsThePersonaHeader(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	setup := w.APIRuntime().Setup
	if got := setup.PersonaBody(); got != "body text" {
		t.Fatalf("PersonaBody = %q", got)
	}
	if got, want := setup.AgmDir(), e.cfg.DataDir+"/supervisor/AGM"; got != want {
		t.Fatalf("AgmDir = %q, want %q", got, want)
	}
	if err := e.host.LocalFS.MkdirAll(e.ctx, setup.AgmDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	path := setup.AgmDir() + "/persona.md"
	if err := setup.WriteFile(path, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	data, err := e.host.LocalFS.ReadFile(e.ctx, path, 1<<20)
	if err != nil || string(data) != "hello" {
		t.Fatalf("file = %q, %v", data, err)
	}
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/setup.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`pub const BOT_NAME: &str = "` + managerBotName + `";`, `app.data_dir().join("supervisor").join(BOT_NAME)`, "am_base::atomic_file::Mode::Exact(0o644)"} {
		if !strings.Contains(string(src), want) {
			t.Errorf("setup.rs no longer contains %s", want)
		}
	}
}

func TestTheDefaultsMatchTheRustConfigAndFailoverSources(t *testing.T) {
	cfgSrc, err := os.ReadFile("../../../../crates/am-config/src/lib.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"fn default_notify_interval_secs() -> u64 {\n    600\n}",
		"fn default_notify_ack_deadline_secs() -> u64 {\n    1800\n}",
		"fn default_notify_max_attempts() -> i64 {\n    5\n}",
		"fn default_host_disconnected_secs() -> u64 {\n    120\n}",
		"fn default_bot_stopped_secs() -> u64 {\n    300\n}",
		"fn default_assignment_stalled_secs() -> u64 {\n    7200\n}",
		"fn default_assignment_queue_wait_secs() -> u64 {\n    1800\n}",
	} {
		if !strings.Contains(string(cfgSrc), want) {
			t.Errorf("am-config no longer contains %q", want)
		}
	}
	failover, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/failover.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(failover), "pub const STALLED_AFTER_SECS: i64 = 1800;") || ApprovalStalledAfterSecs != 1800 {
		t.Error("STALLED_AFTER_SECS drifted")
	}
	c := DefaultSupervisorConfig()
	if c != (controller.Config{NotifyIntervalSecs: 600, NotifyAckDeadlineSecs: 1800, NotifyMaxAttempts: 5, AssignmentQueueWaitSecs: 1800}) {
		t.Fatalf("DefaultSupervisorConfig = %+v", c)
	}
	th := DefaultThresholds()
	if th.HostDisconnectedSecs != 120 || th.BotStoppedSecs != 300 || th.AssignmentStalledSecs != 7200 || th.NotifyMaxAttempts != 5 || th.ApprovalStalledSecs != 1800 {
		t.Fatalf("DefaultThresholds = %+v", th)
	}
}

func TestReadsComeFromTheShadowDB(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	id, inserted, err := supervisorinbox.PushInbox(e.ctx, e.store, "k1", "ops_alert", nil, nil, nil, map[string]any{"a": 1})
	if err != nil || !inserted {
		t.Fatal(err)
	}
	reads := w.APIRuntime().Reads
	rows, err := reads.Inbox(e.ctx, 100)
	if err != nil || len(rows) != 1 || rows[0].ID != id {
		t.Fatalf("Inbox = %+v, %v", rows, err)
	}
	if n, err := reads.OpenInboxCount(e.ctx); err != nil || n != 1 {
		t.Fatalf("OpenInboxCount = %d, %v", n, err)
	}
	if n, err := reads.PendingCount(e.ctx); err != nil || n != 1 {
		t.Fatalf("PendingCount = %d, %v", n, err)
	}
}

func TestIntentFailuresLandInTheSupervisorInbox(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	inbox := w.FailureInbox()
	err := e.store.Write(e.ctx, func(q db.CoreConn) error {
		return inbox.PushFailed(e.ctx, q, intents.Intent{ID: "i-1", Kind: "restart", SubjectID: "bot-1", Host: "local", Attempts: 3}, "boom")
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := e.count("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='intent_failed' AND event_key='intent_failed:i-1'"); n != 1 {
		t.Fatalf("intent_failed rows = %d", n)
	}
}

const routeUIToken = "ui-supwire-token"

func routed(t *testing.T, e *env, w *Wiring) *int {
	t.Helper()
	t.Setenv(deps.P2GroupsEnv, "supervisor")
	hits := new(int)
	up := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			_, _ = rw.Write([]byte(`{"ok":true}`))
			return
		}
		*hits++
		rw.WriteHeader(http.StatusTeapot)
	})
	deps.Configure(deps.Deps{DB: e.conn, DataDir: e.live, UIToken: auth.Fixed(routeUIToken), Upstream: up,
		ServiceTokens: map[string]auth.Token{"daemon-swap": auth.Fixed("svc-secret")}})
	t.Cleanup(deps.Reset)
	supapi.Configure(w.APIRuntime())
	t.Cleanup(supapi.Reset)
	return hits
}

func send(method, path, body string, h http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, vs := range h {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(rec, r)
	return rec
}

func TestAWrongLeaseTokenIsA403LeaseTokenMismatchAndTheLeaseIsUntouched(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	hits := routed(t, e, w)
	lease, err := store.AcquireLease(e.ctx, e.store, store.AcquireLeaseRequest{Resource: "rebuild", Owner: "ops", ExpiresAt: db.IsoIn(600)})
	if err != nil || lease == nil || lease.LeaseToken == nil {
		t.Fatalf("AcquireLease = %+v, %v", lease, err)
	}
	if _, err := w.APIRuntime().Maintenance.Release(e.ctx, "rebuild", "ops", lease.Fence, store.LeaseProof{Kind: store.LeaseProofToken, Token: "wrong"}); err == nil || err.Error() != "lease_token_mismatch" {
		t.Fatalf("Release with a wrong token = %v, want exactly lease_token_mismatch", err)
	}
	user := http.Header{}
	user.Set("X-AM-Token", routeUIToken)
	body := `{"owner":"ops","fence":` + itoa(lease.Fence) + `,"lease_token":"wrong"}`
	rec := send(http.MethodPost, "/api/supervisor/leases/rebuild/release", body, user)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"reason":"lease_token_mismatch"`) {
		t.Fatalf("release with a wrong token = %d %s", rec.Code, rec.Body)
	}
	held, err := store.LeaseByResource(e.ctx, e.store, "rebuild")
	if err != nil || held == nil || held.ReleasedAt != nil {
		t.Fatalf("the lease changed: %+v, %v", held, err)
	}
	body = `{"owner":"ops","fence":` + itoa(lease.Fence) + `,"lease_token":"` + *lease.LeaseToken + `"}`
	rec = send(http.MethodPost, "/api/supervisor/leases/rebuild/release", body, user)
	if rec.Code != http.StatusOK {
		t.Fatalf("release with the right token = %d %s", rec.Code, rec.Body)
	}
	held, _ = store.LeaseByResource(e.ctx, e.store, "rebuild")
	if held == nil || held.ReleasedAt == nil {
		t.Fatalf("the lease was not released: %+v", held)
	}
	if *hits != 0 {
		t.Fatalf("Go-owned requests reached Rust %d times", *hits)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestAServicePrincipalPassesAccessOnItsScopedSupervisorRoutesOnly(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	hits := routed(t, e, w)
	svc := http.Header{}
	svc.Set("X-AM-Service-Id", "daemon-swap")
	svc.Set("X-AM-Service-Token", "svc-secret")
	rec := send(http.MethodGet, "/api/supervisor/maintenance/safety", "", svc)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"safe"`) {
		t.Fatalf("service maintenance safety = %d %s", rec.Code, rec.Body)
	}
	rec = send(http.MethodGet, "/api/supervisor/health", "", svc)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("service health must pass Access and reach the unported snapshot: %d %s", rec.Code, rec.Body)
	}
	lease, err := store.AcquireLease(e.ctx, e.store, store.AcquireLeaseRequest{Resource: "restart", Owner: "daemon-swap", ExpiresAt: db.IsoIn(600)})
	if err != nil || lease == nil || lease.LeaseToken == nil {
		t.Fatalf("AcquireLease = %+v, %v", lease, err)
	}
	body := `{"owner":"daemon-swap","fence":` + itoa(lease.Fence) + `,"lease_token":"wrong"}`
	rec = send(http.MethodPost, "/api/supervisor/leases/restart/release", body, svc)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"reason":"lease_token_mismatch"`) {
		t.Fatalf("service release with a wrong token = %d %s", rec.Code, rec.Body)
	}
	body = `{"owner":"daemon-swap","fence":` + itoa(lease.Fence) + `,"lease_token":"` + *lease.LeaseToken + `"}`
	if rec := send(http.MethodPost, "/api/supervisor/leases/restart/release", body, svc); rec.Code != http.StatusOK {
		t.Fatalf("service release = %d %s", rec.Code, rec.Body)
	}
	rec = send(http.MethodPost, "/api/supervisor/ops-alerts", `{"source":"daemon-swap","reason":"stale-lock"}`, svc)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "service scope denied") {
		t.Fatalf("service ops alert = %d %s", rec.Code, rec.Body)
	}
	if rec := send(http.MethodPost, "/api/supervisor/leases/rebuild/release", body, svc); rec.Code != http.StatusForbidden {
		t.Fatalf("service release of another resource = %d %s", rec.Code, rec.Body)
	}
	bad := http.Header{}
	bad.Set("X-AM-Service-Id", "daemon-swap")
	bad.Set("X-AM-Service-Token", "wrong")
	if rec := send(http.MethodGet, "/api/supervisor/maintenance/safety", "", bad); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a wrong service token = %d %s", rec.Code, rec.Body)
	}
	user := http.Header{}
	user.Set("X-AM-Token", routeUIToken)
	rec = send(http.MethodPost, "/api/supervisor/ops-alerts", `{"source":"kick","reason":"stale-lock","detail":"d"}`, user)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"queued":true`) {
		t.Fatalf("user ops alert = %d %s", rec.Code, rec.Body)
	}
	if n := e.count("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='ops_alert' AND event_key LIKE 'ops_alert:kick:stale-lock:%'"); n != 1 {
		t.Fatalf("ops_alert rows = %d", n)
	}
	if !e.emits.has("supervisor_changed") {
		t.Fatal("the ops alert was not announced")
	}
	if *hits != 0 {
		t.Fatalf("Go-owned requests reached Rust %d times", *hits)
	}
}

func TestIdleSleepTouchpointPromptWakesASleepingBotUnderTheCallersLock(t *testing.T) {
	e := newEnv(t)
	e.bot("bot-z")
	e.exec("INSERT INTO bot_sleeps (bot_id,native_session_id,idle_minutes,slept_at) VALUES ('bot-z','sid-old',90,?)", db.Now())
	w := e.build()
	guard, err := e.host.BotLock.LockBot(e.ctx, "bot-z")
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Unlock()
	if err := w.IdleSleepWakeLocked(e.ctx, "bot-z", "有新的訊息要送進來"); err != nil {
		t.Fatal(err)
	}
	got := e.log.of("StartBotLockedWith")
	if len(got) != 1 || got[0].Args[0] != "bot-z" {
		t.Fatalf("starter saw %+v", got)
	}
	opts := got[0].Args[1].(ports.StartOpts)
	if !opts.ResumeNative || !opts.ResumeRequired || opts.ResumeSession == nil || *opts.ResumeSession != "sid-old" {
		t.Fatalf("wake opts = %+v", opts)
	}
	if !e.emits.has("bot_changed") {
		t.Fatal("the wake was not announced")
	}
	if err := w.IdleSleepWakeLocked(e.ctx, "bot-awake", "x"); err != nil || len(e.log.of("StartBotLockedWith")) != 1 {
		t.Fatalf("a bot that is not asleep was started: %v", err)
	}
}

func TestIdleSleepTouchpointARunningBotLosesItsSleepMarker(t *testing.T) {
	e := newEnv(t)
	e.bot("bot-r")
	e.exec("INSERT INTO bot_sleeps (bot_id,native_session_id,idle_minutes,slept_at) VALUES ('bot-r','sid-old',90,?)", db.Now())
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,native_session_id,started_at) VALUES ('run-r','bot-r','running','idle','sid-1',?)", db.IsoIn(-600))
	w := e.build()
	woke, err := w.IdleSleepWake(e.ctx, "bot-r", "使用者按了啟動")
	if err != nil || woke {
		t.Fatalf("IdleSleepWake = %v, %v", woke, err)
	}
	if n := e.count("SELECT COUNT(*) FROM bot_sleeps WHERE bot_id='bot-r'"); n != 0 {
		t.Fatalf("sleep markers left = %d", n)
	}
	if len(e.log.of("StartBotLockedWith")) != 0 {
		t.Fatal("a running bot was started again")
	}
}

func TestIdleSleepTouchpointStatusObservationsAndRunRetentionAreExposed(t *testing.T) {
	w := newEnv(t).build()
	w.ObserveStatus("run-o", "idle")
	w.RetainRuns([]string{"run-o"})
	w.RetainRuns(nil)
}

func TestIdleSleepTouchpointTheTickSegmentIsWiredToTheBackgroundSpawner(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	if w.Segments.Spawn == nil || w.Sleep.Turns == nil || w.Sleep.Locks == nil || w.Sleep.Probes == nil || w.Sleep.Background == nil || w.Sleep.Panes == nil || w.Sleep.FS == nil {
		t.Fatalf("idle sleep deps = %+v", w.Sleep)
	}
	w.Segments.IdleSleep(e.ctx)
	if slices.Contains(w.Segments.Skipped(), "idle_sleep") {
		t.Fatal("the idle sleep segment was skipped")
	}
	ran := make(chan struct{})
	w.Segments.Spawn(func() { close(ran) })
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("the idle sleep sweep was not spawned")
	}
}

func TestTheTickRunsThroughTheLoopControllerAndNamesWhatItSkips(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	w.Loop.Controller.Tick(e.ctx)
	if len(e.log.of("StuckSweep")) != 1 {
		t.Fatalf("judge stuck sweep ran %d times", len(e.log.of("StuckSweep")))
	}
	skipped := w.Segments.Skipped()
	slices.Sort(skipped)
	if !slices.Equal(skipped, []string{"responder_notify"}) {
		t.Fatalf("skipped segments = %v", skipped)
	}
	stats := w.Timing.Snapshot(e.host.Clock.Now())
	if len(stats) == 0 {
		t.Fatal("the tick recorded no timing")
	}
}

func TestTheWatchdogSegmentRunsOnceAManagerStarterIsWired(t *testing.T) {
	e := newEnv(t)
	e.cfg.Sources.StartManager = func(context.Context, string) error { return nil }
	w := e.build()
	w.Segments.Watchdog(e.ctx)
	if slices.Contains(w.Segments.Skipped(), "watchdog") {
		t.Fatal("the watchdog was skipped although a starter is wired")
	}
}

func TestTheControllerLoopStartsForTheStoredGenerationAndJoinsOnShutdown(t *testing.T) {
	e := newEnv(t)
	e.bot("agm-bot")
	if err := store.SetEnv(e.ctx, e.store, "agm-bot", "p", "/tmp"); err != nil {
		t.Fatal(err)
	}
	w := e.build()
	t.Cleanup(func() { supapi.LiveGeneration.Store(-1) })
	loops := w.Loops()
	loops[1].Run(e.ctx)
	sup, err := store.GetOrInit(e.ctx, e.store)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for supapi.LiveGeneration.Load() != sup.Generation {
		if time.Now().After(deadline) {
			t.Fatalf("live generation = %d, want %d", supapi.LiveGeneration.Load(), sup.Generation)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := NewControllerRuntime(w.Loop, ports.ModeReplay).SpawnSupervisorController(e.ctx, sup.Generation); err != nil {
		t.Fatal(err)
	}
	e.bg.Stop()
	if left := e.bg.WaitFor(10 * time.Second); len(left) != 0 {
		t.Fatalf("unfinished after shutdown: %v", left)
	}
}

func TestTheHealthLoopOpensAnIncidentForAFailingClassifierAndStopsOnCancel(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	for i := uint32(0); i < health.ClassifyFailureLimit; i++ {
		w.Incidents.IncClassifyFailure()
	}
	w.Health.Pass(e.ctx)
	if n := e.count("SELECT COUNT(*) FROM supervisor_incidents WHERE kind=? AND resolved_at IS NULL", health.KindClassifyFailing); n != 1 {
		t.Fatalf("open classify incidents = %d", n)
	}
	w.Incidents.ResetClassifyFailure()
	w.Health.Pass(e.ctx)
	if n := e.count("SELECT COUNT(*) FROM supervisor_incidents WHERE kind=? AND resolved_at IS NULL", health.KindClassifyFailing); n != 0 {
		t.Fatalf("classify incidents still open = %d", n)
	}

	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{})
	w.Health.Every = time.Millisecond
	go func() {
		defer close(done)
		w.Loops()[0].Run(ctx)
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the health loop did not stop")
	}
}

func TestTheHealthLoopQueuesOneHealthChangeWhenASnapshotSourceIsWired(t *testing.T) {
	e := newEnv(t)
	status := "degraded"
	e.cfg.Snapshot = func(context.Context) (map[string]any, error) {
		return map[string]any{
			"status":           status,
			"supervisor":       map[string]any{"status": "running"},
			"manager_health":   map[string]any{"status": status},
			"responder_health": map[string]any{"status": "healthy"},
		}, nil
	}
	w := e.build()
	w.Health.Pass(e.ctx)
	w.Health.Pass(e.ctx)
	if n := e.count("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='health_changed'"); n != 1 {
		t.Fatalf("health_changed events = %d, want 1", n)
	}
	if !e.emits.has("supervisor_health") {
		t.Fatal("the health snapshot was not emitted")
	}
}

func TestTheTurnFeedForwardsDoneEventsAndReportsLag(t *testing.T) {
	bus := eventbus.NewTurnBus()
	items, stop := Feed{Bus: bus}.Subscribe()
	bus.Send(eventbus.TurnEvent{BotID: "b", TurnID: "t", Status: "completed"})
	select {
	case it := <-items:
		if it.Event == nil || it.Event.BotID != "b" || it.Event.TurnID != "t" || !it.Event.Done {
			t.Fatalf("item = %+v", it)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	stop()
	if _, open := <-items; open {
		t.Fatal("the feed stayed open after stop")
	}

	lagged, stopLag := Feed{Bus: bus}.Subscribe()
	defer stopLag()
	for i := 0; i < eventbus.Capacity+50; i++ {
		bus.Send(eventbus.TurnEvent{BotID: "b", TurnID: "t", Status: "in_flight"})
	}
	sawLag := false
	deadline := time.After(10 * time.Second)
	for !sawLag {
		select {
		case it, ok := <-lagged:
			if !ok {
				t.Fatal("the feed closed before reporting lag")
			}
			sawLag = it.Lagged > 0
		case <-deadline:
			t.Fatal("lag was never reported")
		}
	}
	closed, _ := Feed{}.Subscribe()
	if _, open := <-closed; open {
		t.Fatal("a feed without a bus must be closed")
	}
}

func TestTheOperationLockIsTheOneTheControllerUses(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	locker := w.APIRuntime().Lock
	locker.Lock()
	ctx, cancel := context.WithTimeout(e.ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := w.Lock.Lock(ctx); err == nil {
		t.Fatal("the controller lock was free while the API held the operation lock")
	}
	locker.Unlock()
	unlock, err := w.Lock.Lock(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}

func TestTheLazyPortsFailClosedUntilTheirOwnerIsWiredThenForward(t *testing.T) {
	e := newEnv(t)
	var panes ports.RunPaneReader
	var hostRT ports.HostRuntime
	lp := LazyPanes{Get: func() ports.RunPaneReader { return panes }, Mode: ports.ModeReplay}
	lh := LazyHostRuntime{Get: func() ports.HostRuntime { return hostRT }, Mode: ports.ModeReplay}
	var pe *ports.PortError
	if _, err := lp.ReadRunPane(e.ctx, "b", nil, "p", "", 10); !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("unwired panes = %v", err)
	}
	if _, err := lh.CurrentFence(e.ctx, "local"); !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("unwired host runtime = %v", err)
	}
	if _, err := lh.IsConnected(e.ctx, ports.HostFence{}, ""); err == nil {
		t.Fatal("an unwired host runtime reported a connection state")
	}
	panes, hostRT = e.host.RunPaneReader, e.host.HostRuntime
	if _, err := lp.ReadRunPane(e.ctx, "b", nil, "p", "", 10); errors.As(err, &pe) && pe.Message == "run pane reader is not wired" {
		t.Fatalf("panes still unwired: %v", err)
	}
	if _, err := lh.SessionForRun(e.ctx, "run"); errors.As(err, &pe) && pe.Message == "host runtime is not wired" {
		t.Fatalf("host runtime still unwired: %v", err)
	}
	if lp.PortMode() != ports.ModeReplay || lh.PortMode() != ports.ModeReplay {
		t.Fatal("lazy ports must carry the runtime mode")
	}
}
