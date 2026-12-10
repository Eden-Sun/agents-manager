package loginprompt

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const host = "local"

var ctx = context.Background()

type world struct {
	mu        sync.Mutex
	gen       uint64
	known     map[string]bool
	calls     []string
	tasks     *portstest.FakeBgTasks
	reg       *Registry
	svc       *Service
	store     *db.CoreStore
	gateError error
	fenceErr  error
	noFence   bool
}

func (w *world) rec(s string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, s)
}

func (w *world) snapshot() []string {
	w.tasks.Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.calls...)
}

func (w *world) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	if w.gateError != nil {
		return false, w.gateError
	}
	if fence.Generation != w.gen {
		return false, nil
	}
	return true, fn(ctx)
}

func (w *world) Fence(_ context.Context, h ports.HostID) (*ports.HostFence, error) {
	if w.fenceErr != nil || w.noFence {
		return nil, w.fenceErr
	}
	return &ports.HostFence{HostID: h, Generation: w.gen}, nil
}

func (w *world) IdentityKnown(h, identity string) bool { return h == host && w.known[identity] }

func (w *world) HostChanged(_ context.Context, fence ports.HostFence) {
	w.rec("host_changed:" + fence.HostID)
}

func (w *world) SpawnAuthPush(_ context.Context, h, kind, identity string) {
	w.rec("auth_push:" + h + ":" + kind + ":" + identity)
}

func (w *world) ClearAuthPush(h, kind, identity string) {
	w.rec("clear_push:" + h + ":" + kind + ":" + identity)
}

func (w *world) ClearAuthPushAllKinds(h, identity string) {
	w.rec("clear_push_all:" + h + ":" + identity)
}

func (w *world) RecheckIdentityLogin(_ context.Context, h, identity string, _ ports.HostFence) {
	w.rec("recheck:" + h + ":" + identity)
}

func (w *world) OnTurnAuthFailure(_ context.Context, bot db.Bot, _ ports.HostFence) {
	w.rec("agy_auth:" + bot.ID)
}

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, identity, hook_token, created_at) VALUES
 ('b','p','b','claude','cc2','h1','t'),
 ('cx','p','cx','codex','co1','h2','t'),
 ('u','p','u','claude',NULL,'h3','t'),
 ('g','p','g','claude','cc-gone','h4','t'),
 ('a','p','a','agy','ag1','h5','t'),
 ('k','p','k','grok','gk','h6','t'),
 ('w','p','w','claude','  ','h7','t');
INSERT INTO runs (id, bot_id, state, agent_status, runtime_identity, started_at) VALUES ('r','b','running','idle','cc1','t');
`

func newWorld(t *testing.T) *world {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	w := &world{gen: 1, known: map[string]bool{"cc1": true, "cc2": true, "co1": true}, tasks: &portstest.FakeBgTasks{}, reg: NewRegistry(), store: store}
	svc, err := New(Deps{Store: store, Registry: w.reg, Hosts: w, Identities: w, Events: w, Push: w, Recheck: w, Agy: w, Tasks: w.tasks, Lifetime: ctx})
	if err != nil {
		t.Fatal(err)
	}
	w.svc = svc
	return w
}

func (w *world) bot(t *testing.T, id string) db.Bot {
	t.Helper()
	var bot *db.Bot
	if err := w.store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	}); err != nil || bot == nil {
		t.Fatal(id, err)
	}
	return *bot
}

func (w *world) fence() *ports.HostFence { return &ports.HostFence{HostID: host, Generation: w.gen} }

func TestTheSnapshotCarriesLoginNeededOnlyForMarkedIdentities(t *testing.T) {
	r := NewRegistry()
	r.now = func() string { return "2026-12-10T00:00:00.000Z" }
	snap := func() map[string]any {
		return r.Decorate(host, map[string]any{"cc1": map[string]any{"logged_in": true}, "cc2": map[string]any{"logged_in": true}})
	}
	if _, ok := snap()["cc1"].(map[string]any)["login_needed"]; ok {
		t.Fatal("unmarked identity carries login_needed")
	}
	if !r.Mark(host, "cc1", ViaTurn) || r.Mark(host, "cc1", ViaTurn) {
		t.Fatal("mark must report only the first insert")
	}
	got := snap()
	n := got["cc1"].(map[string]any)["login_needed"].(map[string]any)
	if n["via"] != ViaTurn || n["since"] != "2026-12-10T00:00:00.000Z" {
		t.Fatal(n)
	}
	if _, ok := got["cc2"].(map[string]any)["login_needed"]; ok {
		t.Fatal("other identities untouched")
	}
	if _, ok := r.Get("mac_builder", "cc1"); ok {
		t.Fatal("other host")
	}
	if !r.Clear(host, "cc1") || r.Clear(host, "cc1") {
		t.Fatal("clear must report only a real removal")
	}
}

func TestAnAuthFailureMarksTheIdentityAndPushesTheSnapshotOnce(t *testing.T) {
	w := newWorld(t)
	bot := w.bot(t, "cx")
	if err := w.svc.OnAuthFailure(ctx, bot, w.fence()); err != nil {
		t.Fatal(err)
	}
	if got := w.snapshot(); !slices.Equal(sorted(got), []string{"auth_push:local:codex:co1", "host_changed:local", "recheck:local:co1"}) {
		t.Fatal("the first failure pushes", got)
	}
	first, ok := w.reg.Get(host, "co1")
	if !ok || first.Via != ViaTurn {
		t.Fatal(first, ok)
	}
	if err := w.svc.OnAuthFailure(ctx, bot, w.fence()); err != nil {
		t.Fatal(err)
	}
	if again, _ := w.reg.Get(host, "co1"); again.Since != first.Since {
		t.Fatal("same logout keeps its since")
	}
	want := []string{"host_changed:local", "auth_push:local:codex:co1", "recheck:local:co1", "recheck:local:co1"}
	if got := w.snapshot(); !slices.Equal(sorted(got), sorted(want)) {
		t.Fatal(got)
	}
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}

func TestUnboundBotsUnknownIdentitiesOtherKindsAndMissingFencesAreIgnored(t *testing.T) {
	w := newWorld(t)
	for _, id := range []string{"u", "g", "k"} {
		if err := w.svc.OnAuthFailure(ctx, w.bot(t, id), w.fence()); err != nil {
			t.Fatal(id, err)
		}
	}
	if err := w.svc.OnAuthFailure(ctx, w.bot(t, "cx"), nil); err != nil {
		t.Fatal(err)
	}
	if !w.reg.Empty() {
		t.Fatal("nothing should be marked")
	}
	if got := w.snapshot(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestAnAgyAuthFailureGoesToAgyAuthOnlyWithAnAdmittedGeneration(t *testing.T) {
	w := newWorld(t)
	agy := w.bot(t, "a")
	if err := w.svc.OnAuthFailure(ctx, agy, nil); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.OnAuthFailure(ctx, agy, w.fence()); err != nil {
		t.Fatal(err)
	}
	if got := w.snapshot(); !slices.Equal(got, []string{"agy_auth:a"}) || !w.reg.Empty() {
		t.Fatal(got)
	}
}

func TestANormalReplyClearsTheMarker(t *testing.T) {
	w := newWorld(t)
	cx := w.bot(t, "cx")
	w.reg.Mark(host, "co1", ViaTurn)
	if err := w.svc.OnTurnOK(ctx, cx, w.fence()); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.reg.Get(host, "co1"); ok {
		t.Fatal("a good turn clears the marker")
	}
	if got := w.snapshot(); !slices.Equal(got, []string{"host_changed:local", "clear_push:local:codex:co1"}) {
		t.Fatal(got)
	}
	if err := w.svc.OnTurnOK(ctx, cx, w.fence()); err != nil || len(w.snapshot()) != 2 {
		t.Fatal("nothing marked: nothing pushed", err)
	}
}

func TestAnAuthFailureIsChargedToTheIdentityTheRunStartedWith(t *testing.T) {
	w := newWorld(t)
	if err := w.svc.OnAuthFailure(ctx, w.bot(t, "b"), w.fence()); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.reg.Get(host, "cc1"); !ok {
		t.Fatal("the run's identity cc1 broke")
	}
	if _, ok := w.reg.Get(host, "cc2"); ok {
		t.Fatal("the configured cc2 did not break")
	}
}

func TestAStaleAuthFailureDoesNotMarkTheRepointedHostIdentity(t *testing.T) {
	w := newWorld(t)
	admitted := w.fence()
	w.gen++
	if err := w.svc.OnAuthFailure(ctx, w.bot(t, "b"), admitted); err != nil {
		t.Fatal(err)
	}
	if !w.reg.Empty() || len(w.snapshot()) != 0 {
		t.Fatal("an old generation must not mark or recheck the new one")
	}
}

func TestAGoodTurnClearsTheMarkerOfTheIdentityTheRunStartedWith(t *testing.T) {
	w := newWorld(t)
	w.reg.Mark(host, "cc1", ViaTurn)
	if err := w.svc.OnTurnOK(ctx, w.bot(t, "b"), w.fence()); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.reg.Get(host, "cc1"); ok {
		t.Fatal("cc1 cleared")
	}
}

func TestAStaleSuccessDoesNotClearTheRepointedHostIdentityMarker(t *testing.T) {
	w := newWorld(t)
	admitted := w.fence()
	w.gen++
	w.reg.Mark(host, "cc1", ViaTurn)
	if err := w.svc.OnTurnOK(ctx, w.bot(t, "b"), admitted); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.reg.Get(host, "cc1"); !ok {
		t.Fatal("an old generation's success must not clear the new marker")
	}
}

func TestForgettingAHostDropsOnlyThatHostsMarkers(t *testing.T) {
	r := NewRegistry()
	r.Mark("mac_builder", "cc1", ViaTurn)
	r.Mark(host, "cc1", ViaTurn)
	if !r.ForgetHost("mac_builder") {
		t.Fatal("forget")
	}
	if _, ok := r.Get("mac_builder", "cc1"); ok {
		t.Fatal("old machine marker kept")
	}
	if _, ok := r.Get(host, "cc1"); !ok {
		t.Fatal("other host affected")
	}
	if r.ForgetHost("mac_builder") {
		t.Fatal("already gone")
	}
}

func TestClearAndPushOnlyPushesARealClear(t *testing.T) {
	w := newWorld(t)
	w.svc.ClearAndPush(ctx, host, "cc1")
	if got := w.snapshot(); len(got) != 0 {
		t.Fatal("nothing was marked: nothing pushed", got)
	}
	w.reg.Mark(host, "cc1", ViaTurn)
	w.svc.ClearAndPush(ctx, host, "cc1")
	if got := w.snapshot(); !slices.Equal(got, []string{"host_changed:local", "clear_push_all:local:cc1"}) {
		t.Fatal(got)
	}
}

func TestGateErrorsSurfaceAndMissingDepsAreRefused(t *testing.T) {
	w := newWorld(t)
	w.gateError = errors.New("gate down")
	if err := w.svc.OnAuthFailure(ctx, w.bot(t, "cx"), w.fence()); !errors.Is(err, w.gateError) {
		t.Fatal(err)
	}
	if _, err := New(Deps{Store: w.store}); !errors.Is(err, ErrMissingDeps) {
		t.Fatal(err)
	}
}

func TestABlankIdentityIsNeverMarked(t *testing.T) {
	w := newWorld(t)
	w.known["  "], w.known[""] = true, true
	if err := w.svc.OnAuthFailure(ctx, w.bot(t, "w"), w.fence()); err != nil {
		t.Fatal(err)
	}
	if !w.reg.Empty() || len(w.snapshot()) != 0 {
		t.Fatal("a blank identity names nobody")
	}
}

func TestATurnOKOnlyClearsForClaudeOrCodexWithAnAdmittedCurrentGeneration(t *testing.T) {
	w := newWorld(t)
	w.reg.Mark(host, "gk", ViaTurn)
	w.reg.Mark(host, "co1", ViaTurn)
	if err := w.svc.OnTurnOK(ctx, w.bot(t, "k"), w.fence()); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.OnTurnOK(ctx, w.bot(t, "cx"), nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.reg.Get(host, "gk"); !ok {
		t.Fatal("grok has no login prompt")
	}
	if _, ok := w.reg.Get(host, "co1"); !ok {
		t.Fatal("no admitted generation: nothing cleared")
	}
	admitted := w.fence()
	w.gen++
	if err := w.svc.OnTurnOK(ctx, w.bot(t, "cx"), admitted); err != nil {
		t.Fatal(err)
	}
	if got := w.snapshot(); len(got) != 0 {
		t.Fatal("a stale success pushes nothing", got)
	}
	w.gateError = errors.New("gate down")
	if err := w.svc.OnTurnOK(ctx, w.bot(t, "cx"), w.fence()); !errors.Is(err, w.gateError) {
		t.Fatal(err)
	}
}

func TestClearAndPushStillClearsThePushWhenTheHostFenceIsUnreadable(t *testing.T) {
	w := newWorld(t)
	w.fenceErr = errors.New("no host")
	w.reg.Mark(host, "cc1", ViaTurn)
	w.svc.ClearAndPush(ctx, host, "cc1")
	w.fenceErr, w.noFence = nil, true
	w.reg.Mark(host, "cc1", ViaTurn)
	w.svc.ClearAndPush(ctx, host, "cc1")
	if got := w.snapshot(); !slices.Equal(got, []string{"clear_push_all:local:cc1", "clear_push_all:local:cc1"}) {
		t.Fatal(got)
	}
}

func TestNewRefusesAnyMissingInterfaceDep(t *testing.T) {
	w := newWorld(t)
	full := Deps{Store: w.store, Registry: w.reg, Hosts: w, Identities: w, Events: w, Push: w, Recheck: w, Agy: w, Tasks: w.tasks, Lifetime: ctx}
	missing := full
	missing.Hosts = nil
	if _, err := New(missing); !errors.Is(err, ErrMissingDeps) {
		t.Fatal(err)
	}
	missing = full
	missing.Lifetime = nil
	if _, err := New(missing); !errors.Is(err, ErrMissingDeps) {
		t.Fatal(err)
	}
}
