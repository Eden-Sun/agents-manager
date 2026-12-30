package relay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/spawnhints"
)

type fakeHerdr struct {
	mu     sync.Mutex
	panes  map[string]*PaneInfo
	agents []ChildAgent
	err    error
}

func (f *fakeHerdr) PaneGet(_ context.Context, pane string) (*PaneInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return f.panes[pane], nil
}

func (f *fakeHerdr) AgentList(context.Context) ([]ChildAgent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ChildAgent(nil), f.agents...), f.err
}

func (f *fakeHerdr) AgentListFor(ctx context.Context, _, _ string) ([]ChildAgent, bool, error) {
	a, err := f.AgentList(ctx)
	return a, true, err
}

type herdrAgents struct{ h *fakeHerdr }

func (a herdrAgents) AgentList(ctx context.Context, host, session string) ([]ChildAgent, bool, error) {
	return a.h.AgentListFor(ctx, host, session)
}

type fakeFence struct {
	key     string
	current bool
	session *string
	herdr   *fakeHerdr
}

func (f *fakeFence) AuthorityKey() string { return f.key }
func (f *fakeFence) IsCurrentNow() bool   { return f.current }
func (f *fakeFence) RunCurrent(ctx context.Context, fn func(context.Context) error) (error, bool) {
	if !f.current {
		return nil, false
	}
	return fn(ctx), true
}
func (f *fakeFence) SessionForBot(context.Context, string) *string { return f.session }
func (f *fakeFence) Herdr(context.Context, string) SpawnHerdr {
	if f.herdr == nil {
		return nil
	}
	return f.herdr
}

type fakeHosts struct {
	mu     sync.Mutex
	fences map[string]*fakeFence
}

func (f *fakeHosts) Fence(_ context.Context, host string) SpawnFence {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fc, ok := f.fences[host]; ok {
		return fc
	}
	return nil
}

type fakeRoles struct{ deny bool }

func (f fakeRoles) SpawnAuthority(context.Context, string) error {
	if f.deny {
		return errors.New("denied")
	}
	return nil
}

type pretrustCall struct {
	Kind     string
	Identity *string
	Cwd      string
}

type fakeSupport struct {
	mu         sync.Mutex
	identities []Identity
	models     map[string]any
	pretrust   []pretrustCall
	warnings   []string
	notes      map[string]string
	noteErr    error
	claims     []string
	claimErr   error
	passes     int
	immediate  int
	hosts      map[string]string
	purposes   map[string]string
}

func (f *fakeSupport) IdentitiesForHost(context.Context, string) []Identity { return f.identities }
func (f *fakeSupport) CachedModels(_ context.Context, host, kind string, identity *string) (any, bool) {
	k := host + "/" + kind
	if identity != nil {
		k += "/" + *identity
	}
	m, ok := f.models[k]
	return m, ok
}
func (f *fakeSupport) PretrustForStart(_ context.Context, _, kind string, identity *string, _, cwd string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pretrust = append(f.pretrust, pretrustCall{kind, identity, cwd})
	return f.warnings
}
func (f *fakeSupport) NotePurpose(_ context.Context, host, pane, bot, purpose string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noteErr != nil {
		return f.noteErr
	}
	if f.notes == nil {
		f.notes, f.hosts, f.purposes = map[string]string{}, map[string]string{}, map[string]string{}
	}
	f.notes[pane], f.hosts[pane], f.purposes[pane] = bot, host, purpose
	return nil
}
func (f *fakeSupport) ClaimForRun(_ context.Context, bot, run, pane string) error {
	f.claims = append(f.claims, bot+"|"+run+"|"+pane)
	return f.claimErr
}
func (f *fakeSupport) ScheduleDeferredPass(string) { f.passes++ }
func (f *fakeSupport) RequestImmediatePass(string) { f.immediate++ }

type spawnFix struct {
	*env
	herdr   *fakeHerdr
	fence   *fakeFence
	hosts   *fakeHosts
	support *fakeSupport
	parent  string
	token   string
	run     string
}

func newSpawn(t *testing.T) *spawnFix {
	e := newEnv(t)
	sess := "test"
	h := &fakeHerdr{panes: map[string]*PaneInfo{}}
	f := &spawnFix{env: e, herdr: h, fence: &fakeFence{key: "local#1", current: true, session: &sess, herdr: h}, support: &fakeSupport{}}
	f.hosts = &fakeHosts{fences: map[string]*fakeFence{"local": f.fence}}
	e.deps.Gate, e.deps.Hosts, e.deps.Roles, e.deps.Support, e.deps.Herdr = NewGate(), f.hosts, fakeRoles{}, f.support, herdrAgents{h}
	f.parent = e.bot("parent", "claude")
	f.token = "tok-" + f.parent
	f.run = db.NewULID()
	e.exec("INSERT INTO runs(id,bot_id,state,agent_status,workspace_id,pane_id,agent_name,herdr_session,started_at) VALUES(?,?,'running','idle','ws-1',?,'agent','test',?)", f.run, f.parent, "pane-"+f.parent, db.Now())
	return f
}

func (f *spawnFix) hdr() http.Header {
	h := http.Header{}
	h.Set("X-AM-Bot-Token", f.token)
	return h
}

func (f *spawnFix) begin(b SpawnBegin) SpawnResult {
	if b.BotID == "" {
		b.BotID = f.parent
	}
	return f.deps.SpawnBegin(f.ctx, f.hdr(), b)
}

func (f *spawnFix) reserve() string {
	f.t.Helper()
	r := f.begin(SpawnBegin{})
	if r.Status != http.StatusOK {
		f.t.Fatalf("begin: %v", r.Body)
	}
	return r.Body["permit_id"].(string)
}

func (f *spawnFix) finish(permit, pane string) SpawnResult {
	return f.deps.SpawnFinish(f.ctx, f.hdr(), SpawnFinish{BotID: f.parent, PermitID: permit, PaneID: pane, Purpose: "login shell"})
}

func (g *Gate) age(bot, id string, d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if p := g.permits[bot][id]; p != nil {
		p.at = g.now().Add(-d)
	}
}

func (g *Gate) active(bot, id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.permits[bot][id]
	return p != nil && p.alive(g.now())
}

func TestGateRotationBlocksNewSpawnsButLetsExistingFinish(t *testing.T) {
	t.Parallel()
	g := NewGate()
	b := "gate-test"
	if g.Reserve(b, "before-rotation", PermitTTL, nil) != nil {
		t.Fatal("reserve")
	}
	if err := g.BeginRotation(b); err != nil {
		t.Fatalf("rotation must start with a permit open: %v", err)
	}
	if g.BeginRotation(b) != ErrAlreadyRotating {
		t.Fatal("double rotation")
	}
	if err := g.Reserve(b, "during-rotation", PermitTTL, nil); !errors.Is(err, ErrRotationPending) {
		t.Fatalf("reserve during rotation err = %v", err)
	}
	if _, err := g.ClaimFinish(b, "before-rotation", "w1:p1"); err != nil {
		t.Fatalf("existing permit must finish during rotation: %v", err)
	}
	if !g.CompleteFinish(b, "before-rotation", "w1:p1") {
		t.Fatal("complete during rotation")
	}
	g.EndRotation(b)
	if g.Reserve(b, "after-aborted-rotation", PermitTTL, nil) != nil {
		t.Fatal("after abort")
	}
}

func TestGateExpiredPermitDoesNotBlockRotation(t *testing.T) {
	t.Parallel()
	g := NewGate()
	_ = g.Reserve("ttl", "stuck", PermitTTL, nil)
	g.age("ttl", "stuck", PermitTTL+time.Second)
	if g.BeginRotation("ttl") != nil || g.active("ttl", "stuck") {
		t.Fatal("expired permit blocks")
	}
}

func TestGatePermitBoundToOnePaneAndAbortCannotRaceFinish(t *testing.T) {
	t.Parallel()
	g := NewGate()
	b, p := "single-pane", "one-use"
	_ = g.Reserve(b, p, PermitTTL, nil)
	if _, err := g.ClaimFinish(b, p, "w1:p1"); err != nil {
		t.Fatal(err)
	}
	if g.Release(b, p) {
		t.Fatal("abort raced finish")
	}
	if _, err := g.ClaimFinish(b, p, "w1:p2"); err != ErrFinishInProgress {
		t.Fatal(err)
	}
	g.UnclaimFinish(b, p, "w1:p1")
	if _, err := g.ClaimFinish(b, p, "w1:p2"); err != ErrFinishPaneMismatch {
		t.Fatal(err)
	}
	if _, err := g.ClaimFinish(b, p, "w1:p1"); err != nil {
		t.Fatal(err)
	}
	if !g.CompleteFinish(b, p, "w1:p1") {
		t.Fatal("complete")
	}
	if _, err := g.ClaimFinish(b, p, "w1:p1"); err != ErrFinishMissing {
		t.Fatal(err)
	}
}

func TestPermitLifetimeIsBounded(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]time.Duration{"": PermitTTL, "abc": PermitTTL, "30000": PermitTTL, "120000": 150 * time.Second, "999999999999": MaxPermitTTL, " +120000 ": 150 * time.Second, "-5": PermitTTL, "99999999999999999999999": PermitTTL} {
		if got := PermitTTLFor(in); got != want {
			t.Errorf("%q: %v want %v", in, got, want)
		}
	}
}

func TestRotationFenceClearsOnClose(t *testing.T) {
	t.Parallel()
	g := NewGate()
	fc, err := BeginRotationFence(g, "b")
	if err != nil {
		t.Fatal(err)
	}
	if g.Reserve("b", "p", PermitTTL, nil) == nil {
		t.Fatal("fenced")
	}
	fc.Close()
	fc.Close()
	if g.Reserve("b", "p", PermitTTL, nil) != nil {
		t.Fatal("cleared")
	}
	if _, err := BeginRotationFence(nil, "b"); err == nil {
		t.Fatal("nil gate must refuse")
	}
}

func modelSnapshot(t *testing.T) any {
	v, err := serdejson.DecodeAny(`{"models": [
		{"id": "gpt-6.9-astra"},
		{"id": "gpt-6-astra", "description": "Previous generation"},
		{"id": "preview-id", "display_name": "GPT-6.10-Astra"},
		{"id": "gpt-99-astra", "description": "Previous generation"},
		{"id": "gpt-7-sol"},
		{"id": "gpt-6-luna", "description": "Previous generation"}
	]}`)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSpawnModelAliasUsesLatestCurrentFamilyMember(t *testing.T) {
	t.Parallel()
	s := modelSnapshot(t)
	for req, want := range map[string]string{"AsTrA": "preview-id", "sol": "gpt-7-sol", "gpt-6.9-astra": "", "gpt-6-luna": "", "gpt-99-astra": "", "terra": "", "unknown": "", "ſol": ""} {
		got, err := ResolveSpawnModel(s, req)
		if err != nil {
			t.Fatalf("%s: %v", req, err)
		}
		if (got == nil) != (want == "") || (got != nil && *got != want) {
			t.Errorf("%s: %v", req, got)
		}
	}
	if _, err := ResolveSpawnModel(s, "gpt-6-astra"); err == nil || !strings.Contains(err.Error(), "preview-id") {
		t.Fatal(err)
	}
	if m, err := ResolveSpawnModel(nil, "astra"); m != nil || err != nil {
		t.Fatal("no snapshot")
	}
}

func TestSpawnBeginChecksTheRequestedIdentityCache(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	f.support.identities = []Identity{{Name: "codex-test", Kind: "codex"}}
	f.support.models = map[string]any{"local/codex/codex-test": modelSnapshot(t)}
	call := func(model, identity string) SpawnResult {
		return f.begin(SpawnBegin{Purpose: "agent", Kind: "codex", Identity: identity, Model: model})
	}
	r := call("gpt-6-astra", "codex-test")
	if r.Status != http.StatusUnprocessableEntity || r.Body["reason"] != "previous_model_generation" || r.Body["permit_id"] != nil {
		t.Fatal(r)
	}
	for _, c := range [][3]string{{"astra", "codex-test", "preview-id"}, {"gpt-6.9-astra", "codex-test", ""}, {"gpt-6-astra", "", ""}, {"", "codex-test", ""}} {
		r := call(c[0], c[1])
		if r.Status != http.StatusOK {
			t.Fatal(r)
		}
		got, _ := r.Body["resolved_model"].(string)
		if got != c[2] {
			t.Fatalf("%v: %v", c, r.Body)
		}
		f.deps.Gate.Release(f.parent, r.Body["permit_id"].(string))
	}
}

func TestSpawnBeginResolvesClaudeMetaAPIAliasOnlyForMetaParents(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	f.exec("UPDATE bots SET kind='muse-claude', model='muse-ember-1.1-api' WHERE id=?", f.parent)
	r := f.begin(SpawnBegin{Purpose: "agent", Kind: "muse-claude", Model: "muse-ember-1.1-api"})
	if r.Status != http.StatusOK {
		t.Fatal(r)
	}
	if got, _ := r.Body["resolved_model"].(string); got != "muse-ember-1.1" {
		t.Fatalf("resolved = %v", r.Body)
	}
	f.deps.Gate.Release(f.parent, r.Body["permit_id"].(string))
	f.exec("UPDATE bots SET model='sonnet' WHERE id=?", f.parent)
	r = f.begin(SpawnBegin{Purpose: "agent", Kind: "muse-claude", Model: "muse-wonder-1.0-api"})
	if r.Status != http.StatusBadRequest || r.Body["reason"] != "meta_model_forbidden" {
		t.Fatalf("other meta models must be refused at spawn: %v", r)
	}
	r = f.begin(SpawnBegin{Purpose: "agent", Kind: "muse-claude", Model: "muse-ember-1.1-api"})
	if r.Status != http.StatusOK {
		t.Fatal(r)
	}
	if _, ok := r.Body["resolved_model"]; ok {
		t.Fatalf("plan parent must not resolve the meta alias: %v", r.Body)
	}
	f.deps.Gate.Release(f.parent, r.Body["permit_id"].(string))
}

type fakeSpawnPlans struct{ plan string }

func (f fakeSpawnPlans) PlanForAccount(quota.Identities, string, string, *string) (string, bool) {
	return f.plan, f.plan != ""
}

func TestSpawnBeginRefusesPlanBlockedMuseModel(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	f.exec("UPDATE bots SET kind='muse', model='muse-ember-1.1' WHERE id=?", f.parent)
	f.deps.Quotas = fakeSpawnPlans{plan: "Muse Code Everyday Usage"}
	r := f.begin(SpawnBegin{Purpose: "agent", Kind: "muse", Model: "muse-wonder-1.0"})
	if r.Status != http.StatusBadRequest || r.Body["reason"] != "meta_model_forbidden" {
		t.Fatalf("a plan-blocked muse model must be refused at spawn: %v", r)
	}
	if msg, _ := r.Body["error"].(string); !strings.Contains(msg, "目前方案（Muse Code Everyday Usage）不能用 muse-wonder-1.0") {
		t.Fatalf("the refusal must name the plan and model: %v", r.Body)
	}
	r = f.begin(SpawnBegin{Purpose: "agent", Kind: "muse", Model: "muse-ember-1.1"})
	if r.Status != http.StatusOK {
		t.Fatalf("the allowed muse model must spawn: %v", r)
	}
}

func TestSpawnBeginRefusesNoModelWhenCachedDefaultBlocked(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	f.exec("UPDATE bots SET kind='muse', model='muse-ember-1.1' WHERE id=?", f.parent)
	f.deps.Quotas = fakeSpawnPlans{plan: "Muse Code Everyday Usage"}
	f.support.models = map[string]any{
		"local/muse": map[string]any{"models": []map[string]any{
			{"id": "muse-ember-1.1"},
			{"id": "muse-wonder-1.0", "is_default": true},
		}},
	}
	r := f.begin(SpawnBegin{Purpose: "agent", Kind: "muse"})
	if r.Status != http.StatusBadRequest || r.Body["reason"] != "meta_model_forbidden" {
		t.Fatalf("no model with a blocked cached default must be refused at spawn: %v", r)
	}
	if msg, _ := r.Body["error"].(string); !strings.Contains(msg, "不能用預設模型 muse-wonder-1.0") {
		t.Fatalf("the refusal must name the blocked default: %v", r.Body)
	}
	f.support.models["local/muse"] = map[string]any{"models": []map[string]any{
		{"id": "muse-ember-1.1", "is_default": true},
	}}
	r = f.begin(SpawnBegin{Purpose: "agent", Kind: "muse"})
	if r.Status != http.StatusOK {
		t.Fatalf("an allowed cached default must spawn: %v", r)
	}
	f.support.models = nil
	r = f.begin(SpawnBegin{Purpose: "agent", Kind: "muse"})
	if r.Status != http.StatusOK {
		t.Fatalf("no cached list must spawn as today: %v", r)
	}
}

func TestSpawnBeginRefusesMuseKindMetaAPI(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	f.exec("UPDATE bots SET kind='muse', model='muse-ember-1.1-api' WHERE id=?", f.parent)
	r := f.begin(SpawnBegin{Purpose: "agent", Kind: "muse", Model: "muse-ember-1.1-api"})
	if r.Status != http.StatusBadRequest || r.Body["reason"] != "meta_model_forbidden" {
		t.Fatalf("muse kind must not spawn with the Meta API model: %v", r)
	}
	f.exec("UPDATE bots SET model='muse-ember-1.1' WHERE id=?", f.parent)
	r = f.begin(SpawnBegin{Purpose: "agent", Kind: "muse", Model: "muse-ember-1.1-api"})
	if r.Status != http.StatusBadRequest || r.Body["reason"] != "meta_model_forbidden" {
		t.Fatalf("subscription muse parent must not spawn the API alias either: %v", r)
	}
}

func TestSpawnBeginRefusesMetaSpawnAfterAutoStopDeadline(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	f.exec("UPDATE bots SET kind='muse-claude', model='muse-ember-1.1-api' WHERE id=?", f.parent)
	f.env.deps.Config = portstest.NewFakeConfigReader(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{
		Enabled: true, AutoStop: true, StopAt: "2026-12-16T15:59:00+08:00",
	}})
	f.env.deps.Clock = portstest.NewFakeClock(time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC).UnixMilli())
	r := f.begin(SpawnBegin{Purpose: "agent", Kind: "muse-claude", Model: "muse-ember-1.1-api"})
	if r.Status != http.StatusConflict || r.Body["reason"] != "meta_api_auto_stop" {
		t.Fatalf("due meta spawn must be refused: %v", r)
	}
	f.env.deps.Clock = portstest.NewFakeClock(time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC).UnixMilli())
	r = f.begin(SpawnBegin{Purpose: "agent", Kind: "muse-claude", Model: "muse-ember-1.1-api"})
	if r.Status != http.StatusOK {
		t.Fatalf("before deadline spawn must pass: %v", r)
	}
}

func TestChildCredentialIsNotIssuedForOccupiedPane(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	f.herdr.panes["w1:p-busy"] = &PaneInfo{}
	f.herdr.agents = []ChildAgent{{PaneID: "w1:p-busy"}}
	r := f.begin(SpawnBegin{Purpose: "agent", PaneID: "w1:p-busy", ChildName: "other-child"})
	if r.Status != http.StatusConflict {
		t.Fatal(r)
	}
	if n := f.str("SELECT count(*) FROM child_credentials"); *n != "0" {
		t.Fatal(*n)
	}
	if f.deps.Gate.BeginRotation(f.parent) != nil {
		t.Fatal("permit leaked")
	}
}

func TestSpawnBeginIssuesChildCredentialForEmptyPane(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	cwd := "/work/tree"
	f.herdr.panes["w1:p-new"] = &PaneInfo{Cwd: &cwd}
	r := f.begin(SpawnBegin{Purpose: "agent", PaneID: "w1:p-new", ChildName: "kid", Kind: "agy"})
	if r.Status != http.StatusOK || r.Body["spawn_id"] == nil || r.Body["child_token"] == nil {
		t.Fatal(r)
	}
	h := f.str("SELECT token_hash FROM child_credentials WHERE spawn_id=? AND state='pending' AND pane_id='w1:p-new' AND host='local' AND herdr_session='test'", r.Body["spawn_id"])
	if h == nil || *h != HashChildToken(r.Body["child_token"].(string)) {
		t.Fatal("credential")
	}
	if len(f.support.pretrust) != 1 || f.support.pretrust[0].Cwd != cwd || f.support.pretrust[0].Kind != "agy" {
		t.Fatal(f.support.pretrust)
	}
	bad := f.begin(SpawnBegin{Purpose: "agent", PaneID: "w1:p-new", ChildName: "bad name", Kind: "agy"})
	if bad.Status != http.StatusBadRequest {
		t.Fatal(bad)
	}
}

func TestSpawnPretrustIdentitySelection(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	f.exec("UPDATE bots SET identity='cc1' WHERE id=?", f.parent)
	f.support.identities = []Identity{{Name: "cc2", Kind: "claude"}, {Name: "ag1", Kind: "agy"}}
	cwd := "/w"
	f.herdr.panes["w1:p"] = &PaneInfo{ForegroundCwd: &cwd}
	for _, c := range [][3]string{{"claude", "cc2", "cc2"}, {"claude", "ag1", "cc1"}, {"claude", "nope", "cc1"}, {"claude", "", "cc1"}, {"agy", "ag1", "ag1"}, {"agy", "", ""}, {"codex", "", ""}} {
		f.support.pretrust = nil
		r := f.begin(SpawnBegin{Purpose: "agent", PaneID: "w1:p", ChildName: "kid", Kind: c[0], Identity: c[1]})
		if r.Status != http.StatusOK || len(f.support.pretrust) != 1 {
			t.Fatalf("%v: %v", c, r)
		}
		got := ""
		if p := f.support.pretrust[0].Identity; p != nil {
			got = *p
		}
		if got != c[2] {
			t.Fatalf("%v: %q", c, got)
		}
		f.deps.Gate.Release(f.parent, r.Body["permit_id"].(string))
	}
	f.support.pretrust = nil
	r := f.begin(SpawnBegin{Purpose: "agent", PaneID: "w1:p", ChildName: "kid", Kind: "other"})
	if r.Status != http.StatusOK || len(f.support.pretrust) != 0 {
		t.Fatal("non-agent kind must not pretrust")
	}
	f.support.warnings = []string{"write failed"}
	r = f.begin(SpawnBegin{Purpose: "agent", PaneID: "w1:p", ChildName: "kid", Kind: "agy"})
	if r.Status != http.StatusOK {
		t.Fatal("pretrust failure must only warn")
	}
}

func TestFinishingASpawnForAPlainShellPaneRegistersIt(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	p := f.reserve()
	f.herdr.panes["w1:p-shell"] = &PaneInfo{}
	r := f.finish(p, "w1:p-shell")
	if r.Status != http.StatusOK || r.Body["registered"] != true || f.support.notes["w1:p-shell"] != f.parent {
		t.Fatal(r)
	}
	r = f.finish(p, "w1:p-shell")
	if r.Status != http.StatusConflict || r.Body["reason"] != "spawn_permit_missing" {
		t.Fatal(r)
	}
}

func TestFinishingASpawnForAnUnknownPaneStaysFenced(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	p := f.reserve()
	r := f.finish(p, "w1:p-retry")
	if r.Status != http.StatusServiceUnavailable || r.Body["reason"] != "spawn_pane_unverified" {
		t.Fatal(r)
	}
	if !f.deps.Gate.active(f.parent, p) {
		t.Fatal("still fenced")
	}
	f.herdr.panes["w1:p-retry"] = &PaneInfo{}
	r = f.finish(p, "w1:p-retry")
	if r.Status != http.StatusOK {
		t.Fatal(r)
	}
}

func TestALongAgentStartTimeoutKeepsItsPermitUntilFinish(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	r := f.begin(SpawnBegin{TimeoutMs: "120000"})
	p := r.Body["permit_id"].(string)
	f.deps.Gate.age(f.parent, p, 100*time.Second)
	if !f.deps.Gate.active(f.parent, p) {
		t.Fatal("long permit must still be active")
	}
	f.herdr.panes["w1:p9"] = &PaneInfo{}
	if r := f.finish(p, "w1:p9"); r.Status != http.StatusOK {
		t.Fatal(r)
	}
	q := f.reserve()
	f.deps.Gate.age(f.parent, q, PermitTTL+time.Second)
	if f.deps.Gate.BeginRotation(f.parent) != nil {
		t.Fatal("expired quick permit blocks")
	}
}

func TestASpawnPermitCannotRegisterAPaneAfterItsHostIsRepointed(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	p := f.reserve()
	f.hosts.fences["local"] = &fakeFence{key: "local#2", current: true, session: f.fence.session, herdr: f.herdr}
	f.herdr.panes["w1:pane-7"] = &PaneInfo{}
	r := f.finish(p, "w1:pane-7")
	if r.Status != http.StatusConflict || r.Body["reason"] != "spawn_host_superseded" || len(f.support.notes) != 0 {
		t.Fatal(r)
	}
	if f.deps.Gate.BeginRotation(f.parent) != nil {
		t.Fatal("rejected permit must be dropped")
	}
}

func TestSpawnFinishSupersededRunAndSessionAreRejected(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	p := f.reserve()
	f.herdr.panes["w1:x"] = &PaneInfo{}
	f.exec("UPDATE runs SET state='exited' WHERE id=?", f.run)
	if r := f.finish(p, "w1:x"); r.Body["reason"] != "spawn_run_superseded" {
		t.Fatal(r)
	}
	g := newSpawn(t)
	p = g.reserve()
	g.herdr.panes["w1:x"] = &PaneInfo{}
	g.exec("UPDATE runs SET herdr_session='other' WHERE id=?", g.run)
	if r := g.finish(p, "w1:x"); r.Body["reason"] != "spawn_session_superseded" {
		t.Fatal(r)
	}
	h := newSpawn(t)
	p = h.reserve()
	h.herdr.panes["w1:x"] = &PaneInfo{}
	h.support.noteErr = errors.New("db")
	if r := h.finish(p, "w1:x"); r.Status != http.StatusServiceUnavailable || r.Body["reason"] != "pane_registration_failed" {
		t.Fatal(r)
	}
	h.support.noteErr = nil
	if r := h.finish(p, "w1:x"); r.Status != http.StatusOK {
		t.Fatal("retry after transient failure", r)
	}
}

func TestSpawnAuthIsFailClosed(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	bad := http.Header{}
	bad.Set("X-AM-Bot-Token", "wrong")
	if r := f.deps.SpawnBegin(f.ctx, bad, SpawnBegin{BotID: f.parent}); r.Status != http.StatusUnauthorized {
		t.Fatal(r)
	}
	if r := f.deps.SpawnBegin(f.ctx, http.Header{}, SpawnBegin{BotID: f.parent}); r.Status != http.StatusUnauthorized {
		t.Fatal(r)
	}
	mixed := f.hdr()
	mixed.Set("X-AM-Child-Token", "x")
	if r := f.deps.SpawnBegin(f.ctx, mixed, SpawnBegin{BotID: f.parent}); r.Status != http.StatusUnauthorized || r.Body["reason"] != "mixed_proof" {
		t.Fatal(r)
	}
	f.exec("INSERT INTO shared_bots(bot_id,workspace,profile,created_at) VALUES(?,?,'restricted',?)", f.parent, "ws", db.Now())
	if r := f.begin(SpawnBegin{}); r.Status != http.StatusForbidden || r.Body["reason"] != "restricted_bot" {
		t.Fatal(r)
	}
	g := newSpawn(t)
	g.deps.Gate = nil
	if r := g.begin(SpawnBegin{}); r.Status != http.StatusServiceUnavailable {
		t.Fatal(r)
	}
	h := newSpawn(t)
	h.deps.Hosts = nil
	if r := h.begin(SpawnBegin{}); r.Status != http.StatusConflict || r.Body["reason"] != "spawn_host_unavailable" {
		t.Fatal(r)
	}
	i := newSpawn(t)
	i.exec("UPDATE projects SET mode='expert' WHERE id=?", i.pid)
	i.deps.Roles = nil
	if r := i.begin(SpawnBegin{Purpose: "agent"}); r.Status != http.StatusForbidden || r.Body["reason"] != "expert_no_child" {
		t.Fatal(r)
	}
	if r := i.begin(SpawnBegin{Purpose: "pane"}); r.Status != http.StatusOK {
		t.Fatal(r)
	}
	j := newSpawn(t)
	j.fence.current = false
	if r := j.begin(SpawnBegin{}); r.Status != http.StatusConflict || r.Body["reason"] != "spawn_authority_changed" {
		t.Fatal(r)
	}
	if j.deps.Gate.BeginRotation(j.parent) != nil {
		t.Fatal("permit leaked")
	}
	k := newSpawn(t)
	k.deps.Roles = fakeRoles{deny: true}
	k.herdr.panes["w1:p"] = &PaneInfo{}
	if r := k.begin(SpawnBegin{Purpose: "agent", PaneID: "w1:p", ChildName: "kid"}); r.Status != http.StatusForbidden {
		t.Fatal(r)
	}
	l := newSpawn(t)
	l.herdr.err = errors.New("down")
	if r := l.begin(SpawnBegin{Purpose: "agent", PaneID: "w1:p", ChildName: "kid"}); r.Status != http.StatusConflict || r.Body["reason"] != "spawn_pane_unverified" {
		t.Fatal(r)
	}
}

func TestSpawnAbortAndClaim(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	p := f.reserve()
	if r := f.deps.SpawnAbort(f.ctx, f.hdr(), SpawnAbort{BotID: f.parent, PermitID: p}); r.Body["released"] != true {
		t.Fatal(r)
	}
	if r := f.deps.SpawnAbort(f.ctx, f.hdr(), SpawnAbort{BotID: f.parent, PermitID: p}); r.Status != http.StatusOK || r.Body["released"] != false {
		t.Fatal(r)
	}
	if r := f.deps.SpawnClaim(f.ctx, f.hdr(), SpawnClaim{BotID: f.parent, ParentRunID: f.run, PaneID: " "}); r.Status != http.StatusBadRequest {
		t.Fatal(r)
	}
	if r := f.deps.SpawnClaim(f.ctx, f.hdr(), SpawnClaim{BotID: f.parent, ParentRunID: f.run, PaneID: "w1:c"}); r.Status != http.StatusOK || f.support.passes != 1 || len(f.support.claims) != 1 {
		t.Fatal(r)
	}
	f.support.claimErr = spawnhints.ErrPaneHeld
	if r := f.deps.SpawnClaim(f.ctx, f.hdr(), SpawnClaim{BotID: f.parent, PaneID: "w1:c"}); r.Status != http.StatusConflict || r.Body["reason"] != "pane_claimed" {
		t.Fatal(r)
	}
	f.support.claimErr = errors.New("db")
	if r := f.deps.SpawnClaim(f.ctx, f.hdr(), SpawnClaim{BotID: f.parent, PaneID: "w1:c"}); r.Status != http.StatusServiceUnavailable {
		t.Fatal(r)
	}
	f.deps.Support = nil
	if r := f.deps.SpawnClaim(f.ctx, f.hdr(), SpawnClaim{BotID: f.parent, PaneID: "w1:c"}); r.Status != http.StatusServiceUnavailable {
		t.Fatal(r)
	}
}

func TestChildCredentialScopeExpiryAndRevocation(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	child := f.bot("credential-child", "claude")
	f.exec("UPDATE bots SET managed_by='child',parent_bot_id=? WHERE id=?", f.parent, child)
	run := db.NewULID()
	pane := "pane-" + child
	f.exec("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,herdr_session,native_session_id,started_at) VALUES(?,?,'running','idle',?,'test','sess-1',?)", run, child, pane, db.Now())
	sess := "sess-1"
	f.herdr.agents = []ChildAgent{{PaneID: pane, NativeSessionID: &sess}}
	spawn, token := db.NewULID(), "child-secret"
	f.exec("INSERT INTO child_credentials(spawn_id,token_hash,parent_bot_id,child_name,host,herdr_session,pane_id,state,created_at,expires_at) VALUES(?,?,?,'kid','local','test',?,'pending',?,?)", spawn, HashChildToken(token), f.parent, pane, db.Now(), db.IsoIn(900))
	auth := func() int {
		p, s := f.deps.AuthenticateChild(f.ctx, spawn, token)
		if p != nil {
			if p.ChildID != child || p.ParentID != f.parent {
				t.Fatal(p)
			}
			return http.StatusOK
		}
		return s
	}
	state := func() string { return *f.str("SELECT state FROM child_credentials WHERE spawn_id=?", spawn) }
	if auth() != http.StatusConflict {
		t.Fatal("pending")
	}
	if _, s := f.deps.AuthenticateChild(f.ctx, spawn, "wrong"); s != http.StatusUnauthorized {
		t.Fatal(s)
	}
	if _, s := f.deps.AuthenticateChild(f.ctx, spawn, ""); s != http.StatusUnauthorized {
		t.Fatal(s)
	}
	if _, s := f.deps.AuthenticateChild(f.ctx, "missing", token); s != http.StatusUnauthorized {
		t.Fatal(s)
	}
	f.exec("UPDATE child_credentials SET state='active',child_bot_id=?,run_id=? WHERE spawn_id=?", child, run, spawn)
	if auth() != http.StatusOK {
		t.Fatal("active")
	}
	h := f.hdr()
	h.Del("X-AM-Bot-Token")
	h.Set("X-AM-Child-Spawn-Id", spawn)
	h.Set("X-AM-Child-Token", token)
	if r := f.deps.SpawnBegin(f.ctx, h, SpawnBegin{BotID: child, Purpose: "agent"}); r.Status != http.StatusForbidden || r.Body["reason"] != "child_scope_denied" {
		t.Fatal(r)
	}
	if r := f.deps.SpawnBegin(f.ctx, h, SpawnBegin{BotID: "someone-else", Purpose: "pane"}); r.Status != http.StatusForbidden {
		t.Fatal(r)
	}
	f.exec("UPDATE runs SET native_session_id=NULL WHERE id=?", run)
	if auth() != http.StatusServiceUnavailable {
		t.Fatal("unproven")
	}
	f.exec("UPDATE runs SET native_session_id='sess-1' WHERE id=?", run)
	f.deps.Herdr = nil
	if auth() != http.StatusServiceUnavailable {
		t.Fatal("nil herdr must fail closed")
	}
	f.deps.Herdr = herdrAgents{f.herdr}
	f.herdr.err = errors.New("down")
	if auth() != http.StatusServiceUnavailable {
		t.Fatal("herdr error")
	}
	f.herdr.err = nil
	f.herdr.agents = []ChildAgent{{PaneID: pane, NativeSessionID: &sess}, {PaneID: pane}}
	if auth() != http.StatusServiceUnavailable {
		t.Fatal("ambiguous")
	}
	other := "sess-2"
	f.herdr.agents = []ChildAgent{{PaneID: pane, NativeSessionID: &other}}
	if auth() != http.StatusUnauthorized || state() != "revoked" {
		t.Fatal("mismatch revokes")
	}
	f.exec("UPDATE child_credentials SET state='active' WHERE spawn_id=?", spawn)
	f.herdr.agents = nil
	if auth() != http.StatusUnauthorized || state() != "revoked" {
		t.Fatal("gone revokes")
	}
	f.exec("UPDATE child_credentials SET state='active' WHERE spawn_id=?", spawn)
	f.herdr.agents = []ChildAgent{{PaneID: pane, NativeSessionID: &sess}}
	f.exec("UPDATE runs SET state='stopped' WHERE id=?", run)
	if auth() != http.StatusUnauthorized {
		t.Fatal("stopped run")
	}
	f.exec("UPDATE runs SET state='running' WHERE id=?", run)
	f.exec("UPDATE bots SET managed_by='user',parent_bot_id=NULL WHERE id=?", child)
	if auth() != http.StatusUnauthorized {
		t.Fatal("unlinked")
	}
	f.exec("UPDATE child_credentials SET state='pending',expires_at=? WHERE spawn_id=?", db.IsoIn(-1), spawn)
	if auth() != http.StatusUnauthorized || state() != "revoked" {
		t.Fatal("expired")
	}
}

func TestCredentialSpawnConstants(t *testing.T) {
	t.Parallel()
	if PermitTTL != 60*time.Second || MaxPermitTTL != 330*time.Second {
		t.Fatalf("permit TTL = %v, max = %v", PermitTTL, MaxPermitTTL)
	}
	wantFamilies := [4]string{"astra", "sol", "terra", "luna"}
	if codexModelFamilies != wantFamilies {
		t.Fatal(codexModelFamilies)
	}
}

type ledgerSupport struct {
	*fakeSupport
	hints spawnhints.Store
}

func (s ledgerSupport) ClaimForRun(ctx context.Context, bot, run, pane string) error {
	return s.hints.ClaimForRun(ctx, bot, run, pane)
}

type fixedSession string

func (s fixedSession) SessionForHost(context.Context, ports.HostID) (ports.SessionID, bool) {
	return string(s), true
}

func TestSpawnClaimWithTheRealLedgerAfterAdoptionAndOverAStalePane(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	clock := portstest.NewFakeClock(1_790_000_000_000)
	f.deps.Support = ledgerSupport{f.support, spawnhints.Store{DB: f.store, Clock: clock, Sessions: fixedSession("test")}}
	kid := f.bot("kid", "claude")
	f.exec("UPDATE bots SET managed_by='child', parent_bot_id=? WHERE id=?", f.parent, kid)
	f.exec("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,herdr_session,started_at) VALUES(?,?,'running','idle','w1:kid','agent','test',?)", db.NewULID(), kid, db.Now())
	if r := f.deps.SpawnClaim(f.ctx, f.hdr(), SpawnClaim{BotID: f.parent, PaneID: "w1:kid"}); r.Status != http.StatusOK {
		t.Fatal("a parent refused its adopted child's pane", r)
	}
	other := f.bot("other", "claude")
	otherHdr := http.Header{}
	otherHdr.Set("X-AM-Bot-Token", "tok-"+other)
	if r := f.deps.SpawnClaim(f.ctx, f.hdr(), SpawnClaim{BotID: f.parent, PaneID: "w1:reuse"}); r.Status != http.StatusOK {
		t.Fatal(r)
	}
	if r := f.deps.SpawnClaim(f.ctx, otherHdr, SpawnClaim{BotID: other, PaneID: "w1:reuse"}); r.Status != http.StatusConflict || r.Body["reason"] != "pane_claimed" {
		t.Fatal("a fresh claim of another live bot was not refused", r)
	}
	clock.Advance(spawnhints.ClaimGrace + time.Minute)
	if r := f.deps.SpawnClaim(f.ctx, otherHdr, SpawnClaim{BotID: other, PaneID: "w1:reuse"}); r.Status != http.StatusOK {
		t.Fatal("a stale claim with no run was not taken over", r)
	}
}

func (g *Gate) backdateRotation(bot string, d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if start, ok := g.rotating[bot]; ok {
		g.rotating[bot] = start.Add(-d)
	}
}

func TestGatePermitCapPerBotRefusesAndRecovers(t *testing.T) {
	t.Parallel()
	g := NewGate()
	for i := 0; i < MaxPermitsPerBot; i++ {
		if err := g.Reserve("cap-bot", fmt.Sprintf("p%d", i), PermitTTL, nil); err != nil {
			t.Fatalf("reserve %d: %v", i, err)
		}
	}
	if err := g.Reserve("cap-bot", "overflow", PermitTTL, nil); !errors.Is(err, ErrPermitCap) {
		t.Fatalf("overflow err = %v; want ErrPermitCap", err)
	}
	if err := g.Reserve("other-bot", "p0", PermitTTL, nil); err != nil {
		t.Fatalf("other bot must not be capped: %v", err)
	}
	g.Release("cap-bot", "p0")
	if err := g.Reserve("cap-bot", "overflow", PermitTTL, nil); err != nil {
		t.Fatalf("reserve after release: %v", err)
	}
}

func TestGateRotationDrainsExistingPermitsWithDeadline(t *testing.T) {
	t.Parallel()
	g := NewGate()
	if err := g.Reserve("drain-bot", "p1", PermitTTL, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.BeginRotation("drain-bot"); err != nil {
		t.Fatalf("rotation must start with a permit open: %v", err)
	}
	if err := g.Reserve("drain-bot", "p2", PermitTTL, nil); !errors.Is(err, ErrRotationPending) {
		t.Fatalf("reserve during rotation err = %v", err)
	}
	if _, err := g.ClaimFinish("drain-bot", "p1", "w1:p1"); err != nil {
		t.Fatalf("existing permit must finish during rotation: %v", err)
	}
	done := make(chan bool, 1)
	go func() { done <- g.WaitDrain(context.Background(), "drain-bot") }()
	select {
	case <-done:
		t.Fatal("drain must wait for the finishing permit")
	case <-time.After(50 * time.Millisecond):
	}
	if !g.CompleteFinish("drain-bot", "p1", "w1:p1") {
		t.Fatal("complete during rotation")
	}
	select {
	case drained := <-done:
		if !drained {
			t.Fatal("drain must report drained")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("drain never returned")
	}
	g.EndRotation("drain-bot")
	if err := g.Reserve("drain-bot", "p3", PermitTTL, nil); err != nil {
		t.Fatalf("reserve after rotation ends: %v", err)
	}
	_ = g.Reserve("drain-bot", "stuck", PermitTTL, nil)
	if _, err := g.ClaimFinish("drain-bot", "stuck", "w1:p2"); err != nil {
		t.Fatal(err)
	}
	if err := g.BeginRotation("drain-bot"); err != nil {
		t.Fatal(err)
	}
	g.backdateRotation("drain-bot", RotationDrainTTL+time.Second)
	if !g.WaitDrain(context.Background(), "drain-bot") {
		t.Fatal("past-deadline permits must be swept so the drain can return")
	}
	if _, err := g.ClaimFinish("drain-bot", "stuck", "w1:p2"); !errors.Is(err, ErrFinishMissing) {
		t.Fatalf("finishing permit past deadline err = %v; want ErrFinishMissing", err)
	}
	g.EndRotation("drain-bot")

	_ = g.Reserve("abort-bot", "p1", PermitTTL, nil)
	if err := g.BeginRotation("abort-bot"); err != nil {
		t.Fatal(err)
	}
	g.EndRotation("abort-bot")
	if err := g.Reserve("abort-bot", "p2", PermitTTL, nil); err != nil {
		t.Fatalf("failed rotation must reopen reserves: %v", err)
	}
}

type fakeSpawnPlansByIdentity struct{ plans map[string]string }

func (f fakeSpawnPlansByIdentity) PlanForAccount(_ quota.Identities, _, _ string, identity *string) (string, bool) {
	k := ""
	if identity != nil {
		k = *identity
	}
	p := f.plans[k]
	return p, p != ""
}

func TestSpawnBeginUsesInheritedIdentityForPlanCheck(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	f.exec("UPDATE bots SET kind='muse', model='muse-ember-1.1', identity='mu-restricted' WHERE id=?", f.parent)
	f.deps.Quotas = fakeSpawnPlansByIdentity{plans: map[string]string{"mu-restricted": "Muse Code Everyday Usage"}}
	r := f.begin(SpawnBegin{Purpose: "agent", Kind: "muse", Model: "muse-wonder-1.0"})
	if r.Status != http.StatusBadRequest || r.Body["reason"] != "meta_model_forbidden" {
		t.Fatalf("child without identity must be checked against the parent restricted identity: %v", r)
	}
	f.exec("UPDATE bots SET identity='mu-free' WHERE id=?", f.parent)
	f.deps.Quotas = fakeSpawnPlansByIdentity{plans: map[string]string{"": "Muse Code Everyday Usage"}}
	r = f.begin(SpawnBegin{Purpose: "agent", Kind: "muse", Model: "muse-wonder-1.0"})
	if r.Status != http.StatusOK {
		t.Fatalf("parent on an unrestricted identity must be allowed even when the default account is restricted: %v", r)
	}
}

func TestSpawnBeginNoModelUsesInheritedIdentityModelList(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	f.exec("UPDATE bots SET kind='muse', model='muse-ember-1.1', identity='mu-restricted' WHERE id=?", f.parent)
	f.deps.Quotas = fakeSpawnPlansByIdentity{plans: map[string]string{"mu-restricted": "Muse Code Everyday Usage"}}
	f.support.models = map[string]any{
		"local/muse": map[string]any{"models": []map[string]any{
			{"id": "muse-ember-1.1", "is_default": true},
		}},
		"local/muse/mu-restricted": map[string]any{"models": []map[string]any{
			{"id": "muse-ember-1.1"},
			{"id": "muse-wonder-1.0", "is_default": true},
		}},
	}
	r := f.begin(SpawnBegin{Purpose: "agent", Kind: "muse"})
	if r.Status != http.StatusBadRequest || r.Body["reason"] != "meta_model_forbidden" {
		t.Fatalf("no-model child must be checked against the inherited identity cached default: %v", r)
	}
}

func TestSpawnBeginUsesRunningIdentityForPlanCheck(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	f.exec("UPDATE bots SET kind='muse', model='muse-ember-1.1', identity='mu-restricted' WHERE id=?", f.parent)
	f.deps.Quotas = fakeSpawnPlansByIdentity{plans: map[string]string{"mu-restricted": "Muse Code Everyday Usage"}}
	f.exec("UPDATE runs SET runtime_identity='mu-free' WHERE id=?", f.run)
	r := f.begin(SpawnBegin{Purpose: "agent", Kind: "muse", Model: "muse-wonder-1.0"})
	if r.Status != http.StatusOK {
		t.Fatalf("running on the unrestricted identity must be allowed even though the configured identity is restricted: %v", r)
	}
	f.exec("UPDATE bots SET identity='mu-free' WHERE id=?", f.parent)
	f.exec("UPDATE runs SET runtime_identity='mu-restricted' WHERE id=?", f.run)
	r = f.begin(SpawnBegin{Purpose: "agent", Kind: "muse", Model: "muse-wonder-1.0"})
	if r.Status != http.StatusBadRequest || r.Body["reason"] != "meta_model_forbidden" {
		t.Fatalf("running on the restricted identity must be refused even though the configured identity is unrestricted: %v", r)
	}
	f.exec("UPDATE runs SET runtime_identity=NULL WHERE id=?", f.run)
	r = f.begin(SpawnBegin{Purpose: "agent", Kind: "muse", Model: "muse-wonder-1.0"})
	if r.Status != http.StatusOK {
		t.Fatalf("an unrecorded running identity falls back to the configured identity: %v", r)
	}
}

func TestSpawnBeginCrossKindParentRunningIdentityIgnored(t *testing.T) {
	t.Parallel()
	f := newSpawn(t)
	f.exec("UPDATE runs SET runtime_identity='cc-special' WHERE id=?", f.run)
	f.deps.Quotas = fakeSpawnPlansByIdentity{plans: map[string]string{"": "Muse Code Everyday Usage"}}
	f.support.models = map[string]any{
		"local/muse": map[string]any{"models": []map[string]any{
			{"id": "muse-wonder-1.0", "is_default": true},
		}},
	}
	r := f.begin(SpawnBegin{Purpose: "agent", Kind: "muse"})
	if r.Status != http.StatusBadRequest || r.Body["reason"] != "meta_model_forbidden" {
		t.Fatalf("a claude parent's running identity must not leak into the muse default account check: %v", r)
	}
	r = f.begin(SpawnBegin{Purpose: "agent", Kind: "muse", Model: "muse-wonder-1.0"})
	if r.Status != http.StatusBadRequest || r.Body["reason"] != "meta_model_forbidden" {
		t.Fatalf("cross-kind child must be checked against the default muse account plan: %v", r)
	}
}
