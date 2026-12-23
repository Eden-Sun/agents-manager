package core

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	harnessSeed = `INSERT INTO projects (id,path,label,host,created_at) VALUES ('p1','/tmp','P1','local','2026-01-01T00:00:00.000Z');`
	coreUIToken = "ui-core-token"
)

type coreEnv struct {
	t      *testing.T
	ctx    context.Context
	store  *db.CoreStore
	conn   *sql.DB
	live   string
	path   string
	rt     *Runtime
	cfg    *fakeConfig
	views  *fakeViews
	hooks  *fakeHooks
	emits  *emitLog
	reloc  *fakeRelocator
	deputy *fakeDeputy
	del    *fakeDelete
	create *fakeCreation
	patch  *fakePatching
}

type emitLog struct {
	mu       sync.Mutex
	all      []string
	payloads []map[string]any
}

func (l *emitLog) emit(kind string, payload map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = append(l.all, kind)
	l.payloads = append(l.payloads, payload)
}

func (l *emitLog) kinds() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.all...)
}

func (l *emitLog) lastPayload() (string, map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.all) == 0 {
		return "", nil
	}
	return l.all[len(l.all)-1], l.payloads[len(l.payloads)-1]
}

func newCoreEnv(t *testing.T) *coreEnv {
	t.Helper()
	live, ro := testdb.Fresh(t, harnessSeed)
	_ = ro.Close()
	shadow := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + shadow + "'"); err != nil {
		t.Fatal(err)
	}
	_ = src.Close()
	rw, err := db.OpenShadowRW(shadow, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	e := &coreEnv{t: t, ctx: context.Background(), store: s, conn: rw, live: live, path: shadow,
		cfg: &fakeConfig{}, views: &fakeViews{}, hooks: &fakeHooks{}, emits: &emitLog{}, reloc: &fakeRelocator{}, deputy: &fakeDeputy{}}
	e.del = &fakeDelete{e: e, purgeOK: true}
	e.create = &fakeCreation{identities: map[string]string{"cc1": "claude"}}
	e.patch = &fakePatching{fleet: map[string]bool{}}
	e.rt = &Runtime{Store: s, Tasks: &portstest.FakeBgTasks{}, Emit: e.emits.emit, Config: e.cfg, Views: e.views, Projects: e.hooks, Relocator: e.reloc, Deputy: e.deputy,
		ExpertGate: func(string) sync.Locker { return &sync.Mutex{} },
		Locks:      portstest.NewFakeBotLock(), Guards: e.del, Intents: e.del, Lifecycle: e.del, Cleanup: e.del, Creation: e.create, Patching: e.patch}
	return e
}

func (e *coreEnv) exec(stmt string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(stmt, args...); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *coreEnv) bot(id, name, token string) {
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,'p1',?,'claude',?,?)", id, name, token, db.Now())
}

func (e *coreEnv) agm() string {
	id := db.NewULID()
	e.bot(id, "AGM", "agm-tok")
	if _, err := store.GetOrInit(e.ctx, e.store); err != nil {
		e.t.Fatal(err)
	}
	if err := store.SetEnv(e.ctx, e.store, id, "p1", "/tmp"); err != nil {
		e.t.Fatal(err)
	}
	if err := store.SetRoleEnv(e.ctx, e.store, store.RolePatrol, id, "p1", "/tmp"); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *coreEnv) call(p auth.Principal, h handlerFunc, method, path, body string) (map[string]any, error) {
	e.t.Helper()
	return e.callCtx(context.Background(), p, h, method, path, body)
}

func (e *coreEnv) callCtx(base context.Context, p auth.Principal, h handlerFunc, method, path, body string) (map[string]any, error) {
	r := httptest.NewRequestWithContext(base, method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	segs := strings.Split(strings.Trim(path, "/"), "/")
	if len(segs) >= 3 {
		r.SetPathValue("id", strings.SplitN(segs[2], "?", 2)[0])
	}
	ctx := withPrincipal(r.Context(), p)
	return h(ctx, e.rt, r.WithContext(ctx))
}

var user = auth.Principal{Kind: auth.User}

func asBot(id string) auth.Principal { return auth.Principal{Kind: auth.Bot, BotID: id} }

func wantLc(t *testing.T, err error, kind ports.LcErrorKind, reason string) *ports.LcError {
	t.Helper()
	lc, ok := err.(*ports.LcError)
	if !ok {
		t.Fatalf("want LcError %s/%s, got %T %v", kind, reason, err, err)
	}
	if lc.Kind != kind || (reason != "" && lc.Body["reason"] != reason) {
		t.Fatalf("got %s %v %q, want %s/%s", lc.Kind, lc.Body, lc.Message, kind, reason)
	}
	return lc
}

type fakeConfig struct {
	mu         sync.Mutex
	created    []NewProjectCfg
	patches    []ProjectPatch
	restored   []Relocation
	deleted    []string
	onDelete   func(id string)
	bots       []namedBot
	botPatches []BotPatch
	onBotPatch func(id string, p BotPatch)
	err        error
}

func (f *fakeConfig) CreateProject(_ context.Context, p NewProjectCfg) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.created = append(f.created, p)
	return nil
}

func (f *fakeConfig) PatchProject(_ context.Context, _ string, p ProjectPatch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.patches = append(f.patches, p)
	return nil
}

func (f *fakeConfig) RestoreProjectPath(_ context.Context, _ string, r Relocation) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restored = append(f.restored, r)
	return nil
}

func (f *fakeConfig) DeleteProject(_ context.Context, id string, held map[string]bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.deleted = append(f.deleted, "project:"+id)
	if f.onDelete != nil {
		f.onDelete(id)
	}
	return nil
}

func (f *fakeConfig) DeleteBot(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.deleted = append(f.deleted, "bot:"+id)
	if f.onDelete != nil {
		f.onDelete(id)
	}
	return nil
}

func (f *fakeConfig) BotEntryJSON(context.Context, string, string) *string {
	s := `{"name":"entry"}`
	return &s
}

func (f *fakeConfig) AddBotEntry(context.Context, string, config.BotCfg) error { return f.err }

func (f *fakeConfig) RemoveBotEntry(context.Context, string, string) error { return f.err }

func (f *fakeConfig) SetBotForkFrom(context.Context, string, string, *string) error { return f.err }

func (f *fakeConfig) CreateBot(_ context.Context, pid string, b NewBotCfg) (CreatedBot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return CreatedBot{}, f.err
	}
	if pid != "p1" {
		return CreatedBot{}, ErrNoProject
	}
	if b.CreateRequestID != nil {
		for _, prev := range f.bots {
			if prev.CreateRequestID != nil && *prev.CreateRequestID == *b.CreateRequestID {
				if *prev.CreateFingerprint == *b.CreateFingerprint {
					return CreatedBot{Replayed: true, BotID: prev.ID, Name: prev.name}, nil
				}
				return CreatedBot{}, &RequestIDReused{BotID: prev.ID}
			}
		}
	}
	name, err := b.PickName(func(n string) bool {
		for _, x := range f.bots {
			if x.name == n {
				return true
			}
		}
		return false
	})
	if err != nil {
		return CreatedBot{}, err
	}
	f.bots = append(f.bots, namedBot{b, name})
	return CreatedBot{BotID: b.ID, Name: name}, nil
}

type namedBot struct {
	NewBotCfg
	name string
}

type fakeViews struct {
	botChanged func(ctx context.Context, botID string) (map[string]any, bool)
}

func (f fakeViews) BotChangedPayload(ctx context.Context, botID string) (map[string]any, bool) {
	if f.botChanged == nil {
		return nil, false
	}
	return f.botChanged(ctx, botID)
}

func (fakeViews) StateJSON(context.Context) (map[string]any, error) {
	return map[string]any{"projects": []any{}}, nil
}

func (fakeViews) ViewForBot(_ context.Context, botID string) (map[string]any, error) {
	return map[string]any{"caller": botID}, nil
}

func (fakeViews) HostBaseline(context.Context) (HostBaselineView, error) {
	return HostBaselineView{Sync: map[string]string{"local": "ask"}}, nil
}

type fakeHooks struct {
	mu        sync.Mutex
	github    []string
	withdrawn []string
}

func (f *fakeHooks) DetectGitHub(_ context.Context, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.github = append(f.github, id)
}

func (f *fakeHooks) WithdrawDisabledSpecialists(_ context.Context, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.withdrawn = append(f.withdrawn, id)
}

func (f *fakeHooks) ReconcileHost(context.Context, string) error { return nil }

type fakeRelocator struct {
	callers   []*string
	authErr   error
	rewrite   error
	released  int
	begun     int
	abandoned []string
}

func (f *fakeRelocator) Begin(_ context.Context, _ string, r *Relocation) error {
	f.begun++
	r.Intent = "intent-1"
	return nil
}

func (f *fakeRelocator) Abandon(_ context.Context, r Relocation, _ string) {
	f.abandoned = append(f.abandoned, r.Intent)
}

func (f *fakeRelocator) Authorize(_ context.Context, caller *string) error {
	f.callers = append(f.callers, caller)
	return f.authErr
}

func (f *fakeRelocator) Prepare(_ context.Context, _ string, raw string) (*Relocation, error) {
	return &Relocation{Old: "/old", New: raw, Host: "local", Label: "P1", Home: "/home", Release: func() { f.released++ }}, nil
}

func (f *fakeRelocator) RewriteDB(context.Context, string, Relocation) error { return f.rewrite }

type fakeDeputy struct {
	got []relay.DeputyCfg
	err error
}

func (f *fakeDeputy) ValidateTarget(_ context.Context, _ string, _ bool, cfg relay.DeputyCfg) error {
	f.got = append(f.got, cfg)
	return f.err
}

type upstreamSpy struct{ hits int }

func (u *upstreamSpy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/healthz" {
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	}
	u.hits++
	w.WriteHeader(http.StatusTeapot)
}

func routedEnv(t *testing.T) (*coreEnv, *upstreamSpy) {
	t.Helper()
	e := newCoreEnv(t)
	t.Setenv(deps.P2GroupsEnv, group)
	up := &upstreamSpy{}
	deps.Configure(deps.Deps{DB: e.conn, DataDir: e.live, UIToken: auth.Fixed(coreUIToken), Upstream: up})
	t.Cleanup(deps.Reset)
	runtime.Store(e.rt)
	t.Cleanup(reset)
	return e, up
}

func send(method, path, body string, h http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, vs := range h {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func botHeaders(id, token string) http.Header {
	h := http.Header{}
	h.Set("X-AM-Bot-Id", id)
	h.Set("X-AM-Bot-Token", token)
	return h
}

func userHeaders() http.Header {
	h := http.Header{}
	h.Set("X-AM-Token", coreUIToken)
	return h
}

func asService() auth.Principal { return auth.Principal{Kind: auth.Service, ServiceID: "svc"} }

type fakeDelete struct {
	e           *coreEnv
	mu          sync.Mutex
	guardErr    error
	beginErr    error
	stopErr     error
	purgeOK     bool
	events      []string
	drafts      []string
	shareErr    error
	stopKeeps   bool
	shareFailID string
	onStop      func(botID string)
	purgeHosts  []string
	revoked     []string
	payloads    []map[string]any
}

func (f *fakeDelete) log(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, s)
}

func (f *fakeDelete) has(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.events, s)
}

func (f *fakeDelete) GuardBotDelete(context.Context, string, *string) error     { return f.guardErr }
func (f *fakeDelete) GuardProjectDelete(context.Context, string, *string) error { return f.guardErr }

func (f *fakeDelete) Begin(_ context.Context, kind, subject, _ string, payload map[string]any) (string, error) {
	if f.beginErr != nil {
		return "", f.beginErr
	}
	f.log("begin:" + kind + ":" + subject)
	f.mu.Lock()
	f.payloads = append(f.payloads, payload)
	f.mu.Unlock()
	return "i-" + subject, nil
}

func (f *fakeDelete) Abandon(_ context.Context, id, _ string) { f.log("abandon:" + id) }
func (f *fakeDelete) Complete(_ context.Context, id string)   { f.log("complete:" + id) }
func (f *fakeDelete) SpawnRetry(id, _ string)                 { f.log("retry:" + id) }

func (f *fakeDelete) StopBotLocked(_ context.Context, g ports.BotLockGuard) error {
	if !g.Held() {
		return errors.New("lock not held")
	}
	f.log("stop:" + g.BotID())
	if f.onStop != nil {
		f.onStop(g.BotID())
	}
	if f.stopErr != nil {
		return f.stopErr
	}
	if !f.stopKeeps {
		f.e.exec("UPDATE runs SET state='exited' WHERE bot_id=?", g.BotID())
	}
	return nil
}

func (f *fakeDelete) MarkRunExited(_ context.Context, runID, _ string) {
	f.log("exited:" + runID)
	f.e.exec("UPDATE runs SET state='exited' WHERE id=?", runID)
}

func (f *fakeDelete) PurgeBotDir(_ context.Context, botID, host string) bool {
	f.log("purge:" + botID)
	f.mu.Lock()
	f.purgeHosts = append(f.purgeHosts, host)
	f.mu.Unlock()
	return f.purgeOK
}

func (f *fakeDelete) ScheduleRetentionAfterDelete() {}
func (f *fakeDelete) SweepSchedules(*string)        {}

func (f *fakeDelete) ClearDrafts(_ context.Context, keys []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drafts = append(f.drafts, keys...)
}

func (f *fakeDelete) RevokeBotShare(_ context.Context, id string) error {
	if id == f.shareFailID {
		return errors.New("boom")
	}
	return f.shareErr
}
func (f *fakeDelete) RevokeProjectShares(_ context.Context, id string) error {
	f.mu.Lock()
	f.revoked = append(f.revoked, id)
	f.mu.Unlock()
	return f.shareErr
}

type fakeCreation struct {
	openAIOK   bool
	disabled   map[string]bool
	identities map[string]string
	reserved   []string
	finished   []bool
	admitted   bool
	released   int
}

func (f *fakeCreation) OpenAIConfigured(context.Context) (string, bool) {
	return "openai.enabled = false", f.openAIOK
}

func (f *fakeCreation) KindDisabled(_ context.Context, host, kind string) bool {
	return f.disabled[host+"/"+kind]
}

func (f *fakeCreation) IdentityKind(_ context.Context, _ string, name string) (string, bool) {
	k, ok := f.identities[name]
	return k, ok
}

func (f *fakeCreation) HostKnown(_ context.Context, host string) bool { return host == "known" }

func (f *fakeCreation) LatestOpus(context.Context, *string) string { return "claude-opus-5-5" }

func (f *fakeCreation) ReserveShareBot(_ context.Context, _, botID, profile string, folder ShareFolder, replay bool) (ShareWorkspace, error) {
	f.reserved = append(f.reserved, profile+":"+folder.Kind+":"+folder.Name+folder.Path)
	return ShareWorkspace{Workspace: "ws-" + botID}, nil
}

func (f *fakeCreation) FinishShareBot(_ context.Context, _, _ string, _ ShareWorkspace, created bool) {
	f.finished = append(f.finished, created)
}

func (f *fakeCreation) KeepNewRemoteShare(context.Context, string) {}

func (f *fakeCreation) AdmitIdentity(string, string, *string) (func(), bool) {
	return func() { f.released++ }, f.admitted
}

func (f *fakeCreation) RequestIDInConfig(context.Context, string) bool { return false }

func (f *fakeConfig) PatchBot(_ context.Context, id string, p BotPatch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.botPatches = append(f.botPatches, p)
	if f.onBotPatch != nil {
		f.onBotPatch(id, p)
	}
	return nil
}

type fakePatching struct {
	holdModel bool
	real      *auth.Resolver
	fleet     map[string]bool
	stampErr  error
	stale     bool
	outcome   LiveOutcome
	applied   [][]string
	deferOK   bool
	relabeled chan string
	baselines []string
	targets   []string
}

func (f *fakePatching) FleetOperatorOver(ctx context.Context, caller string, target db.Bot) (bool, error) {
	if f.real != nil {
		return f.real.FleetOperatorOverPatch(ctx, caller, target)
	}
	return f.fleet[caller], nil
}

func (f *fakePatching) HoldsLiveModel(context.Context, string) bool { return f.holdModel }

func (f *fakePatching) ModelOnlyPatch(ctx context.Context, caller, target string) (bool, error) {
	if f.real != nil {
		return f.real.ModelOnlyPatch(ctx, caller, target)
	}
	return false, nil
}

func (f *fakePatching) LaunchRev(b db.Bot) string {
	return "rev:" + strOr(b.Model) + ":" + strOr(b.Effort)
}

func (f *fakePatching) StampLaunchRevIfMissing(context.Context, db.Run, db.Bot) error {
	return f.stampErr
}

func (f *fakePatching) LaunchRevStale(db.Bot, db.Run) bool { return f.stale }

func (f *fakePatching) ApplyLiveInterrupting(_ context.Context, _ string, fields []string, baseline, target string) (LiveOutcome, bool) {
	f.applied = append(f.applied, fields)
	f.baselines = append(f.baselines, baseline)
	f.targets = append(f.targets, target)
	return f.outcome, false
}

func (f *fakePatching) IsBusyReason(r string) bool { return r == "busy" }

func (f *fakePatching) DeferLive(string, []string, string, string, bool) bool { return f.deferOK }

func (f *fakePatching) RelabelTab(id string) {
	if f.relabeled != nil {
		f.relabeled <- id
	}
}
