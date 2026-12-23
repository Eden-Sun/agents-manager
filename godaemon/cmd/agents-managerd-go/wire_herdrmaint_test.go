package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	apiherdrmaint "github.com/Eden-Sun/agents-manager/godaemon/internal/api/herdrmaint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrmaint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	hmUIToken     = "ui-herdr-maint-token"
	hmGetPath     = "/api/supervisor/herdr-maintenance"
	hmOpenPath    = "/api/supervisor/herdr-maintenance/open"
	hmEndPath     = "/api/supervisor/herdr-maintenance/end"
	hmAGMBot      = "bot-agm"
	hmAGMToken    = "agm-tok"
	hmPlainBot    = "bot-plain"
	hmPlainToken  = "plain-tok"
	hmAGMProject  = "p-agm"
	hmUserProject = "p-user"
	hmPast        = "2020-01-01T00:00:00.000Z"
)

type hmFixture struct {
	t     *testing.T
	c     *core
	hits  *int
	serve func(method, path string, h http.Header, body string) *httptest.ResponseRecorder
}

func hmNew(t *testing.T) *hmFixture {
	t.Helper()
	c := shadowCore(t, nil)
	hits := new(int)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		*hits++
		w.WriteHeader(http.StatusTeapot)
	})
	deps.Configure(deps.Deps{DB: c.conn, DataDir: c.opts.dataDir, UIToken: auth.Fixed(hmUIToken), Upstream: upstream})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "herdr-maintenance")
	handler := routes.Handler(http.NotFoundHandler())
	f := &hmFixture{t: t, c: c, hits: hits}
	f.serve = func(method, path string, h http.Header, body string) *httptest.ResponseRecorder {
		if body == "" {
			body = "{}"
		}
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		for k, vs := range h {
			r.Header[k] = vs
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	t.Cleanup(func() {
		if *hits != 0 {
			t.Errorf("%d herdr maintenance requests were forwarded to Rust instead of being served by Go", *hits)
		}
	})
	f.exec("INSERT INTO projects (id,path,label,created_at) VALUES (?,'/tmp','AGM',?)", hmAGMProject, db.Now())
	f.exec("INSERT INTO projects (id,path,label,created_at) VALUES (?,'/tmp/user','USER',?)", hmUserProject, db.Now())
	f.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,?,'AGM','claude',?,?)", hmAGMBot, hmAGMProject, hmAGMToken, db.Now())
	f.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,?,'plain','claude',?,?)", hmPlainBot, hmUserProject, hmPlainToken, db.Now())
	ctx := context.Background()
	if _, err := store.GetOrInit(ctx, c.store); err != nil {
		t.Fatal(err)
	}
	if err := store.SetEnv(ctx, c.store, hmAGMBot, hmAGMProject, "/tmp"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *hmFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.c.conn.ExecContext(context.Background(), query, args...); err != nil {
		f.t.Fatalf("%s: %v", query, err)
	}
}

func (f *hmFixture) count(query string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.c.conn.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		f.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (f *hmFixture) notes(kind string) int {
	f.t.Helper()
	return f.count("SELECT COUNT(*) FROM supervisor_notes WHERE kind = ?", kind)
}

func (f *hmFixture) windows() int {
	f.t.Helper()
	return f.count("SELECT COUNT(*) FROM herdr_maintenance")
}

func (f *hmFixture) deleted(id string) bool {
	f.t.Helper()
	return f.count("SELECT COUNT(*) FROM bots WHERE id = ? AND deleted_at IS NOT NULL", id) == 1
}

func (f *hmFixture) kid(project, endedAt string) (string, string) {
	f.t.Helper()
	id := db.NewULID()
	name := "kid-" + id
	f.exec(`INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at)
		VALUES (?,?,?,'claude','[]',0,1,'tok','child',?)`, id, project, name, db.Now())
	f.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at, ended_at) VALUES (?,?,'exited','unknown',?,?)",
		db.NewULID(), id, endedAt, endedAt)
	return id, name
}

func (f *hmFixture) agm() http.Header {
	h := http.Header{}
	h.Set("X-AM-Bot-Id", hmAGMBot)
	h.Set("X-AM-Bot-Token", hmAGMToken)
	return h
}

func hmUser() http.Header {
	h := http.Header{}
	h.Set("X-AM-Token", hmUIToken)
	return h
}

func hmBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("body %q is not a JSON object: %v", w.Body.String(), err)
	}
	return out
}

func hmRetired(t *testing.T, body map[string]any) []string {
	t.Helper()
	raw, ok := body["retired_children"].([]any)
	if !ok {
		t.Fatalf("retired_children must be a JSON array, got %#v", body["retired_children"])
	}
	out := make([]string, len(raw))
	for i, v := range raw {
		out[i] = v.(string)
	}
	return out
}

func (f *hmFixture) open(h http.Header, minutes int, reason string) *httptest.ResponseRecorder {
	f.t.Helper()
	body, _ := json.Marshal(map[string]any{"minutes": minutes, "reason": reason})
	return f.serve(http.MethodPost, hmOpenPath, h, string(body))
}

func (f *hmFixture) mustOpen(minutes int) {
	f.t.Helper()
	if w := f.open(f.agm(), minutes, "herdr 0.9.0"); w.Code != http.StatusOK {
		f.t.Fatalf("open = %d %s", w.Code, w.Body)
	}
}

func (f *hmFixture) end(h http.Header) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.serve(http.MethodPost, hmEndPath, h, "{}")
}

type hmTasks struct {
	inner herdrmaint.Spawner
	mu    sync.Mutex
	done  []chan struct{}
}

func (s *hmTasks) Go(ctx context.Context, name string, fn func(context.Context)) {
	d := make(chan struct{})
	s.mu.Lock()
	s.done = append(s.done, d)
	s.mu.Unlock()
	s.inner.Go(ctx, name, func(c context.Context) {
		defer close(d)
		fn(c)
	})
}

func (s *hmTasks) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.done)
}

func (s *hmTasks) wait(t *testing.T, i int) {
	t.Helper()
	s.mu.Lock()
	if i >= len(s.done) {
		s.mu.Unlock()
		t.Fatalf("background task %d was never started (%d started)", i, len(s.done))
	}
	d := s.done[i]
	s.mu.Unlock()
	select {
	case <-d:
	case <-time.After(10 * time.Second):
		t.Fatalf("background task %d did not finish", i)
	}
}

type hmBarrier struct {
	inner   herdrmaint.Guard
	need    int
	mu      sync.Mutex
	arrived int
	release chan struct{}
}

func newHmBarrier(need int) *hmBarrier {
	return &hmBarrier{need: need, release: make(chan struct{})}
}

func (b *hmBarrier) RetirementBlock(ctx context.Context, botID string) (*string, error) {
	b.mu.Lock()
	b.arrived++
	if b.arrived == b.need {
		close(b.release)
	}
	b.mu.Unlock()
	select {
	case <-b.release:
	case <-time.After(10 * time.Second):
		return nil, errors.New("barrier: the other closer never arrived")
	}
	return b.inner.RetirementBlock(ctx, botID)
}

type hmWiring struct {
	clock   ports.Clock
	barrier *hmBarrier
	observe *hmObserve
}

type hmObserve struct {
	guard       herdrmaint.Guard
	retirer     herdrmaint.Retirer
	guardCalls  atomic.Int32
	retireCalls atomic.Int32
}

func (o *hmObserve) RetirementBlock(ctx context.Context, id string) (*string, error) {
	o.guardCalls.Add(1)
	return o.guard.RetirementBlock(ctx, id)
}

func (o *hmObserve) Retire(ctx context.Context, id, why string, mode reconcile.RetireMode) (reconcile.RetireOutcome, error) {
	o.retireCalls.Add(1)
	return o.retirer.Retire(ctx, id, why, mode)
}

func (f *hmFixture) rewire(w hmWiring) (*herdrmaint.Service, *hmTasks) {
	f.t.Helper()
	c := f.c
	tasks := &hmTasks{inner: c.state.Background}
	clock := w.clock
	if clock == nil {
		clock = c.rt.Clock
	}
	guard := c.herdrMaintGuard
	retirer := c.herdrMaintRetirer
	if w.observe != nil {
		w.observe.guard = c.herdrMaintGuard()
		w.observe.retirer = c.herdrMaintRetirer()
		guard = func() herdrmaint.Guard { return w.observe }
		retirer = func() herdrmaint.Retirer { return w.observe }
	}
	if w.barrier != nil {
		w.barrier.inner = c.herdrMaintGuard()
		guard = func() herdrmaint.Guard { return w.barrier }
	}
	svc, err := herdrmaint.New(herdrmaint.Deps{
		Store:    c.store,
		Clock:    clock,
		Spawner:  tasks,
		Lifetime: c.lifetime(),
		Guard:    guard,
		Retirer:  retirer,
		Deferred: c.herdrMaintDeferred,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	c.maint.svc = svc
	if err := apiherdrmaint.Configure(&apiherdrmaint.Runtime{
		Store:      c.store,
		Windows:    svc,
		WindowGaps: svc.Missing,
		NotifyGaps: c.herdrNotifyGaps,
		ResumeGaps: c.herdrResumeGaps,
		Notify:     c.herdrNotify,
		Wake:       c.herdrResumeWake,
		Start:      c.herdrResumeStart,
		Spawn:      func(name string, fn func(context.Context)) { c.state.Background.Go(c.lifetime(), name, fn) },
	}); err != nil {
		f.t.Fatal(err)
	}
	return svc, tasks
}

type hmDBClock struct {
	mu   sync.Mutex
	now  time.Time
	hook func()
}

func (k *hmDBClock) Now() time.Time {
	k.mu.Lock()
	k.now = k.now.Add(time.Millisecond)
	t := k.now
	hook := k.hook
	k.mu.Unlock()
	if hook != nil {
		hook()
	}
	return t
}

func (k *hmDBClock) setHook(fn func()) {
	k.mu.Lock()
	k.hook = fn
	k.mu.Unlock()
}

func hmInsideActive() bool {
	pcs := make([]uintptr, 32)
	n := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		fr, more := frames.Next()
		if strings.HasSuffix(fr.Function, "herdrmaint.(*Service).Active") {
			return true
		}
		if !more {
			return false
		}
	}
}

func TestHerdrMaintenanceOnlyAnAgmRoleCanOpenOrEndAWindow(t *testing.T) {
	f := hmNew(t)
	body := `{"minutes":10,"reason":"herdr 0.9.0"}`
	forbidden := func(what string, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != http.StatusForbidden || hmBody(t, w)["reason"] != "herdr_maintenance_forbidden" {
			t.Fatalf("%s = %d %s, want 403 herdr_maintenance_forbidden", what, w.Code, w.Body)
		}
	}
	forbidden("user without a bot identity opening", f.serve(http.MethodPost, hmOpenPath, hmUser(), body))
	plain := http.Header{}
	plain.Set("X-AM-Bot-Id", hmPlainBot)
	plain.Set("X-AM-Bot-Token", hmPlainToken)
	if w := f.serve(http.MethodPost, hmOpenPath, plain, body); w.Code != http.StatusForbidden || hmBody(t, w)["reason"] != "role_required" {
		t.Fatalf("a plain bot opening = %d %s, want 403 role_required from the policy table", w.Code, w.Body)
	}

	forged := f.agm()
	forged.Set("X-AM-Bot-Token", "guess")
	if w := f.serve(http.MethodPost, hmOpenPath, forged, body); w.Code != http.StatusUnauthorized {
		t.Fatalf("a wrong bot token is stopped by the credential layer: %d %s", w.Code, w.Body)
	}
	if w := f.serve(http.MethodPost, hmOpenPath, http.Header{}, body); w.Code != http.StatusUnauthorized {
		t.Fatalf("no credential at all = %d %s", w.Code, w.Body)
	}
	if n := f.windows(); n != 0 {
		t.Fatalf("a refused open left %d windows", n)
	}
	if n := f.notes("herdr_maintenance_start"); n != 0 {
		t.Fatalf("a refused open wrote %d start notes", n)
	}

	f.mustOpen(10)
	forbidden("user without a bot identity ending", f.end(hmUser()))
	if w := f.end(plain); w.Code != http.StatusForbidden || hmBody(t, w)["reason"] != "role_required" {
		t.Fatalf("a plain bot ending = %d %s, want 403 role_required from the policy table", w.Code, w.Body)
	}
	if w := f.end(forged); w.Code != http.StatusUnauthorized {
		t.Fatalf("ending with a wrong bot token = %d %s", w.Code, w.Body)
	}
	if n := f.windows(); n != 1 {
		t.Fatalf("a refused end must leave the window open, windows = %d", n)
	}
	if n := f.notes("herdr_maintenance_end"); n != 0 {
		t.Fatalf("a refused end wrote %d end notes", n)
	}
}

func TestHerdrMaintenanceWindowHasABoundedLengthAndAnAuditTrail(t *testing.T) {
	f := hmNew(t)
	for _, minutes := range []int{31, 0} {
		if w := f.open(f.agm(), minutes, "herdr 0.9.0"); w.Code != http.StatusBadRequest {
			t.Fatalf("minutes=%d = %d %s, want 400", minutes, w.Code, w.Body)
		}
	}
	if w := f.serve(http.MethodPost, hmOpenPath, f.agm(), `{"minutes":5}`); w.Code != http.StatusBadRequest {
		t.Fatalf("no reason = %d %s, want 400", w.Code, w.Body)
	}
	if w := f.open(f.agm(), 5, "   "); w.Code != http.StatusBadRequest {
		t.Fatalf("blank reason = %d %s, want 400", w.Code, w.Body)
	}
	if n := f.windows(); n != 0 {
		t.Fatalf("a rejected open left %d windows", n)
	}

	w := f.open(f.agm(), 5, "herdr 0.9.0")
	if w.Code != http.StatusOK || hmBody(t, w)["active"] != true {
		t.Fatalf("open = %d %s", w.Code, w.Body)
	}
	if w := f.open(f.agm(), 5, "again"); w.Code != http.StatusConflict {
		t.Fatalf("a second open must not overlap: %d %s", w.Code, w.Body)
	}
	if n := f.windows(); n != 1 {
		t.Fatalf("windows = %d, want exactly one", n)
	}
	if n := f.notes("herdr_maintenance_start"); n != 1 {
		t.Fatalf("start notes = %d, want 1", n)
	}
	got := hmBody(t, f.serve(http.MethodGet, hmGetPath, hmUser(), ""))
	if got["active"] != true || got["max_minutes"] != float64(30) {
		t.Fatalf("GET = %v", got)
	}

	w = f.serve(http.MethodPost, hmEndPath, f.agm(), `{"reason":"upgrade done"}`)
	if body := hmBody(t, w); w.Code != http.StatusOK || body["closed"] != true {
		t.Fatalf("end = %d %s", w.Code, w.Body)
	}
	if n := f.notes("herdr_maintenance_end"); n != 1 {
		t.Fatalf("end notes = %d, want 1", n)
	}
	if n := f.count("SELECT COUNT(*) FROM supervisor_notes WHERE kind = 'herdr_maintenance_end' AND body LIKE '%upgrade done%'"); n != 1 {
		t.Fatalf("the end note must carry the reason")
	}
	if n := f.windows(); n != 0 {
		t.Fatalf("the window is still open after end: %d", n)
	}
	if got := hmBody(t, f.serve(http.MethodGet, hmGetPath, hmUser(), "")); got["active"] != false {
		t.Fatalf("GET after end = %v", got)
	}
}

func TestHerdrMaintenanceCloseRetiresOnlyChildrenThatNeverCameBack(t *testing.T) {
	f := hmNew(t)
	before, _ := f.kid(hmUserProject, hmPast)
	f.mustOpen(10)
	var opened string
	if err := f.c.conn.QueryRow("SELECT opened_at FROM herdr_maintenance").Scan(&opened); err != nil {
		t.Fatal(err)
	}
	lost, lostName := f.kid(hmUserProject, opened)
	back, _ := f.kid(hmUserProject, db.Now())
	f.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES (?,?,'running','idle',?)", db.NewULID(), back, db.Now())

	w := f.end(f.agm())
	body := hmBody(t, w)
	if w.Code != http.StatusOK || body["closed"] != true {
		t.Fatalf("end = %d %s", w.Code, w.Body)
	}
	if got := hmRetired(t, body); len(got) != 1 || got[0] != lostName {
		t.Fatalf("retired_children = %v, want only %s", got, lostName)
	}
	if !f.deleted(lost) {
		t.Fatal("a child that never came back must be retired")
	}
	if f.deleted(back) {
		t.Fatal("a child with a running run must be kept")
	}
	if f.deleted(before) {
		t.Fatal("a child that ended before the window opened must be kept")
	}
}

func TestHerdrMaintenanceCloseKeepsChildrenWithAnAgentNameTakenHold(t *testing.T) {
	f := hmNew(t)
	obs := &hmObserve{}
	f.rewire(hmWiring{observe: obs})
	f.mustOpen(10)
	held, _ := f.kid(hmUserProject, db.Now())
	if err := (reconcile.ChildSafety{Store: f.c.store}).HoldAfterNameTaken(context.Background(), held, "proj-agent-kid"); err != nil {
		t.Fatal(err)
	}

	w := f.end(f.agm())
	body := hmBody(t, w)
	if w.Code != http.StatusOK || body["closed"] != true {
		t.Fatalf("end = %d %s", w.Code, w.Body)
	}
	if f.deleted(held) {
		t.Fatal("an agent_name_taken ownership hold keeps the child alive")
	}
	if got := hmRetired(t, body); len(got) != 0 {
		t.Fatalf("a held child is not reported as retired: %v", got)
	}
	if obs.guardCalls.Load() != 1 || obs.retireCalls.Load() != 0 {
		t.Fatalf("guard calls = %d, retire calls = %d", obs.guardCalls.Load(), obs.retireCalls.Load())
	}
}

func TestHerdrMaintenanceCloseKeepsChildrenDuringTheRestoreRetirementGrace(t *testing.T) {
	f := hmNew(t)
	obs := &hmObserve{}
	f.rewire(hmWiring{observe: obs})
	f.mustOpen(10)
	restoring, _ := f.kid(hmUserProject, db.Now())
	if err := (reconcile.ChildSafety{Store: f.c.store}).RecordRetirementGrace(context.Background(), restoring); err != nil {
		t.Fatal(err)
	}

	w := f.end(f.agm())
	body := hmBody(t, w)
	if w.Code != http.StatusOK || body["closed"] != true {
		t.Fatalf("end = %d %s", w.Code, w.Body)
	}
	if f.deleted(restoring) {
		t.Fatal("an active restore grace keeps the child alive")
	}
	if got := hmRetired(t, body); len(got) != 0 {
		t.Fatalf("a child in its grace is not reported as retired: %v", got)
	}
	if obs.guardCalls.Load() != 1 || obs.retireCalls.Load() != 0 {
		t.Fatalf("guard calls = %d, retire calls = %d", obs.guardCalls.Load(), obs.retireCalls.Load())
	}
}

func TestHerdrMaintenanceCloseDoesNotRetireAnAgmProjectChildAndAsksPatrolInstead(t *testing.T) {
	f := hmNew(t)
	f.mustOpen(10)
	agmKid, _ := f.kid(hmAGMProject, db.Now())
	userKid, userName := f.kid(hmUserProject, db.Now())

	w := f.end(f.agm())
	body := hmBody(t, w)
	if w.Code != http.StatusOK || body["closed"] != true {
		t.Fatalf("end = %d %s", w.Code, w.Body)
	}
	if f.deleted(agmKid) {
		t.Fatal("an AGM project child must not be soft deleted implicitly")
	}
	if !f.deleted(userKid) {
		t.Fatal("an ordinary project child is retired as before")
	}
	if got := hmRetired(t, body); len(got) != 1 || got[0] != userName {
		t.Fatalf("retired_children counts only real retirements: %v", got)
	}
	rows, err := f.c.conn.Query("SELECT bot_id, payload_json FROM supervisor_inbox WHERE kind = 'child_retire_refused'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var seen int
	for rows.Next() {
		var botID, payload string
		if err := rows.Scan(&botID, &payload); err != nil {
			t.Fatal(err)
		}
		seen++
		if botID != agmKid {
			t.Fatalf("the refusal is about %s, want %s", botID, agmKid)
		}
		if !strings.Contains(payload, "herdr_maintenance_closed") {
			t.Fatalf("the refusal must carry the reason: %s", payload)
		}
		if !strings.Contains(payload, "AGM 專案裡的常駐工人") {
			t.Fatalf("the refusal must carry the role: %s", payload)
		}
	}
	if seen != 1 {
		t.Fatalf("child_retire_refused rows = %d, want 1", seen)
	}
}

func TestHerdrMaintenanceStartupThatCannotReadTheWindowKeepsTryingUntilItCan(t *testing.T) {
	f := hmNew(t)
	clock := portstest.NewFakeClock(ports.UnixMillis(time.Now().UnixMilli()))
	svc, tasks := f.rewire(hmWiring{clock: clock})
	ctx := context.Background()
	if w, err := svc.OpenAs(ctx, 10, "patrol", "herdr 0.9.0"); err != nil || w == nil {
		t.Fatalf("OpenAs = %v, %v", w, err)
	}
	lost, _ := f.kid(hmUserProject, db.Now())
	f.exec("UPDATE herdr_maintenance SET until = ?", hmPast)
	l3DDL(t, f.c, "ALTER TABLE herdr_maintenance RENAME TO herdr_maintenance_unreadable")

	svc.ArmOnStartup(ctx)
	if f.deleted(lost) {
		t.Fatal("an unreadable window must not be taken over yet")
	}
	if tasks.count() != 2 {
		t.Fatalf("an unreadable window must start a background retry, tasks = %d", tasks.count())
	}
	if n := f.notes("herdr_maintenance_expired"); n != 0 {
		t.Fatalf("expired notes = %d before the table is readable", n)
	}

	l3DDL(t, f.c, "ALTER TABLE herdr_maintenance_unreadable RENAME TO herdr_maintenance")
	blocked := make(chan struct{})
	go func() {
		clock.BlockUntilWaiters(2)
		close(blocked)
	}()
	select {
	case <-blocked:
	case <-time.After(10 * time.Second):
		t.Fatal("the retry never waited on the clock")
	}
	clock.Advance(reconcile.RecoveryRetryDelay(0))
	tasks.wait(t, 1)

	if n := f.notes("herdr_maintenance_expired"); n != 1 {
		t.Fatalf("expired notes = %d, want exactly 1", n)
	}
	if !f.deleted(lost) {
		t.Fatal("once readable, the expired window is closed and the child that never came back is retired")
	}
	if n := f.windows(); n != 0 {
		t.Fatalf("the expired window is still there: %d", n)
	}
}

func TestHerdrMaintenanceAnExpiredWindowEndsItselfAndNormalRulesResume(t *testing.T) {
	f := hmNew(t)
	f.mustOpen(10)
	lost, lostName := f.kid(hmUserProject, db.Now())
	f.exec("UPDATE herdr_maintenance SET until = ?", hmPast)

	got := hmBody(t, f.serve(http.MethodGet, hmGetPath, hmUser(), ""))
	if got["active"] != false {
		t.Fatalf("a window past its deadline is not maintenance: %v", got)
	}
	if n := f.notes("herdr_maintenance_expired"); n != 1 {
		t.Fatalf("expired notes = %d, want 1", n)
	}
	if !f.deleted(lost) {
		t.Fatal("the child that never came back must be retired")
	}
	if n := f.count("SELECT COUNT(*) FROM supervisor_notes WHERE kind = 'herdr_maintenance_expired' AND body LIKE ?", "%"+lostName+"%"); n != 1 {
		t.Fatal("the expired note lists the retired child")
	}
	active, err := f.c.maint.svc.Active(context.Background())
	if err != nil || active != nil {
		t.Fatalf("Active = %v, %v", active, err)
	}
	if n := f.notes("herdr_maintenance_expired"); n != 1 {
		t.Fatalf("a second read wrote another expired note: %d", n)
	}
}

func TestHerdrMaintenanceAFailedRetirementKeepsTheWindowUntilARetryCanFinish(t *testing.T) {
	f := hmNew(t)
	f.mustOpen(10)
	lost, _ := f.kid(hmUserProject, db.Now())
	l3DDL(t, f.c, "CREATE TRIGGER fail_retire BEFORE UPDATE OF deleted_at ON bots BEGIN SELECT RAISE(ABORT, 'retire boom'); END")

	if w := f.end(f.agm()); w.Code < 500 {
		t.Fatalf("a retirement that cannot be written must fail the whole end, got %d %s", w.Code, w.Body)
	}
	if n := f.windows(); n != 1 {
		t.Fatalf("the window must stay for a retry, windows = %d", n)
	}
	if n := f.notes("herdr_maintenance_end"); n != 0 {
		t.Fatalf("end notes = %d after a failed retirement", n)
	}
	if f.deleted(lost) {
		t.Fatal("the child must not be deleted")
	}

	l3DDL(t, f.c, "DROP TRIGGER fail_retire")
	w := f.end(f.agm())
	body := hmBody(t, w)
	if w.Code != http.StatusOK || body["closed"] != true {
		t.Fatalf("retry end = %d %s", w.Code, w.Body)
	}
	if got := hmRetired(t, body); len(got) != 1 {
		t.Fatalf("retired_children = %v, want 1", got)
	}
	if !f.deleted(lost) {
		t.Fatal("the retry retires the child")
	}
	if n := f.notes("herdr_maintenance_end"); n != 1 {
		t.Fatalf("end notes = %d, want 1", n)
	}
	if n := f.windows(); n != 0 {
		t.Fatalf("the window is still there after the retry: %d", n)
	}
}

func TestHerdrMaintenanceAWindowWhoseStartNoteCannotBeWrittenIsNotLeftOpen(t *testing.T) {
	f := hmNew(t)
	l3DDL(t, f.c, "CREATE TRIGGER fail_note BEFORE INSERT ON supervisor_notes BEGIN SELECT RAISE(ABORT, 'note boom'); END")

	if w := f.open(f.agm(), 10, "note failure"); w.Code < 500 {
		t.Fatalf("an audit trail that cannot be written must fail the open, got %d %s", w.Code, w.Body)
	}
	if n := f.windows(); n != 0 {
		t.Fatalf("the window must not be left open when its note failed: %d", n)
	}

	l3DDL(t, f.c, "DROP TRIGGER fail_note")
	if w := f.open(f.agm(), 10, "note failure"); w.Code != http.StatusOK {
		t.Fatalf("open after the trigger is gone = %d %s", w.Code, w.Body)
	}
	if n := f.notes("herdr_maintenance_start"); n != 1 {
		t.Fatalf("start notes = %d, want 1", n)
	}
	if n := f.windows(); n != 1 {
		t.Fatalf("windows = %d, want 1", n)
	}
}

func TestHerdrMaintenanceTwoConcurrentClosesWriteASingleNote(t *testing.T) {
	f := hmNew(t)
	svc, _ := f.rewire(hmWiring{barrier: newHmBarrier(2)})
	ctx := context.Background()
	w, err := svc.OpenAs(ctx, 10, "patrol", "concurrent close")
	if err != nil || w == nil {
		t.Fatalf("OpenAs = %v, %v", w, err)
	}
	lost, _ := f.kid(hmUserProject, db.Now())

	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := svc.CloseAs(ctx, *w, "patrol", nil)
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("a concurrent CloseAs must not fail: %v", err)
		}
	}
	if n := f.notes("herdr_maintenance_end"); n != 1 {
		t.Fatalf("end notes = %d, want exactly 1", n)
	}
	if n := f.windows(); n != 0 {
		t.Fatalf("the window is still open: %d", n)
	}
	if !f.deleted(lost) {
		t.Fatal("the child that never came back is retired")
	}
}

func TestHerdrMaintenanceEndingAWindowThatWasReplacedInBetweenDoesNotClaimItIsClosed(t *testing.T) {
	f := hmNew(t)
	svc, _ := f.rewire(hmWiring{})
	clk := &hmDBClock{now: time.Now().UTC()}
	restore := db.SetNowFunc(clk.Now)
	t.Cleanup(restore)
	ctx := context.Background()
	w1, err := svc.OpenAs(ctx, 10, "patrol", "first")
	if err != nil || w1 == nil {
		t.Fatalf("OpenAs = %v, %v", w1, err)
	}
	var armed atomic.Bool
	armed.Store(true)
	var swapErr error
	clk.setHook(func() {
		if !hmInsideActive() || !armed.CompareAndSwap(true, false) {
			return
		}
		if _, swapErr = svc.CloseAs(ctx, *w1, "patrol", nil); swapErr != nil {
			return
		}
		_, swapErr = svc.OpenAs(ctx, 10, "patrol", "second")
	})

	w := f.end(f.agm())
	if swapErr != nil {
		t.Fatal(swapErr)
	}
	if armed.Load() {
		t.Fatal("the end request never read the window")
	}
	body := hmBody(t, w)
	if w.Code != http.StatusConflict || body["reason"] != "herdr_maintenance_superseded" {
		t.Fatalf("end = %d %s, want 409 herdr_maintenance_superseded", w.Code, w.Body)
	}
	if n := f.windows(); n != 1 {
		t.Fatalf("the new window must still be open, windows = %d", n)
	}
	var openedAt string
	if err := f.c.conn.QueryRow("SELECT opened_at FROM herdr_maintenance WHERE id = 1").Scan(&openedAt); err != nil {
		t.Fatal(err)
	}
	if openedAt == w1.OpenedAt {
		t.Fatal("the surviving window must be the second one")
	}
	window, _ := body["window"].(map[string]any)
	if window["opened_at"] != openedAt {
		t.Fatalf("the conflict body must describe the new window %s: %s", openedAt, w.Body)
	}
	if n := f.notes("herdr_maintenance_end"); n != 1 {
		t.Fatalf("only the first window's end note exists, got %d", n)
	}
}

func TestHerdrMaintenanceTwoConcurrentEndRequestsReportACloseOnlyOnce(t *testing.T) {
	f := hmNew(t)
	f.rewire(hmWiring{barrier: newHmBarrier(2)})
	f.mustOpen(10)
	f.kid(hmUserProject, db.Now())

	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { results <- f.end(f.agm()) }()
	}
	closed := 0
	for range 2 {
		w := <-results
		if w.Code != http.StatusOK {
			t.Fatalf("a concurrent end = %d %s", w.Code, w.Body)
		}
		if hmBody(t, w)["closed"] == true {
			closed++
		}
	}
	if closed != 1 {
		t.Fatalf("%d requests reported closed:true, want exactly one", closed)
	}
	if n := f.notes("herdr_maintenance_end"); n != 1 {
		t.Fatalf("end notes = %d, want 1", n)
	}
	if n := f.windows(); n != 0 {
		t.Fatalf("the window is still open: %d", n)
	}
}
