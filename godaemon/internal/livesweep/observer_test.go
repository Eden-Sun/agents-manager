package livesweep

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agylive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/bgjobsobs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudelive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/groklive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('c','p','c','claude','h1','t','child');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('g','p','g','grok','h2','t','child');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('a','p','a','agy','h3','t','child');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('x','p','x','codex','h4','t','child');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('mc','p','mc','muse-claude','h5','t','child');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('rc','c','running','idle','pc','test','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('rg','g','running','idle','pg','test','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('ra','a','running','idle','pa','test','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('rx','x','running','idle','px','test','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('rmc','mc','running','idle','pmc','test','t');`

const (
	claudeScreen = "❯ /model sonnet\n  ⎿  Set model to Sonnet 5.5 and saved as your default for new sessions\n"
	grokScreen   = "  ╭──╮\n  │ ❯ │\n  ╰────── Grok 4.7 (low) · always-approve ─╯\n"
	agyRule      = "───────────────────────────────────────────────────────────────"
	agyScreen    = "● Ran\n" + agyRule + "\n>\n" + agyRule + "\n  ? for shortcuts      Gemini 3.8 Flash · high\n\n"
)

type src struct {
	screens   map[string]string
	grokReads int
}

type locked struct{ active map[string]string }

func (l locked) LockBot(context.Context, string) (func(), error) { return func() {}, nil }
func (l locked) ActiveRunID(_ context.Context, bot string) (string, bool) {
	id, ok := l.active[bot]
	return id, ok
}

type claudeDeps struct {
	claudelive.Store
	s *src
}

func (d claudeDeps) LockBot(context.Context, string) (func(), error) { return func() {}, nil }
func (d claudeDeps) FreshVisible(_ context.Context, run db.Run) (string, bool) {
	t, ok := d.s.screens[*run.PaneID]
	return t, ok
}

type grokDeps struct {
	groklive.Store
	locked
	s *src
}

func (d grokDeps) LockBot(ctx context.Context, b string) (func(), error) {
	return d.locked.LockBot(ctx, b)
}
func (d grokDeps) ActiveRunID(ctx context.Context, b string) (string, bool) {
	return d.locked.ActiveRunID(ctx, b)
}
func (d grokDeps) ReadVisible(_ context.Context, _, pane string, _ uint32) (string, bool) {
	d.s.grokReads++
	t, ok := d.s.screens[pane]
	return t, ok
}

type agyDeps struct {
	agylive.Store
	locked
	s *src
}

func (d agyDeps) LockBot(ctx context.Context, b string) (func(), error) {
	return d.locked.LockBot(ctx, b)
}
func (d agyDeps) ActiveRunID(ctx context.Context, b string) (string, bool) {
	return d.locked.ActiveRunID(ctx, b)
}
func (d agyDeps) Read(_ context.Context, _, pane, _ string, _ uint32) (string, bool) {
	t, ok := d.s.screens[pane]
	return t, ok
}

type noCompaction struct{}

func (noCompaction) Update(string, *string, string, uint64) (string, bool) { return "", false }
func (noCompaction) Unapply(string)                                        {}

func newObserver(t *testing.T) (*Observer, *src, *db.CoreStore) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	s := &src{screens: map[string]string{"pc": claudeScreen, "pg": grokScreen, "pa": agyScreen, "px": claudeScreen, "pmc": claudeScreen}}
	emit := func(context.Context, string, map[string]any) {}
	stat := func(context.Context, string) {}
	l := locked{active: map[string]string{"g": "rg", "a": "ra"}}
	sw := &Observer{
		Claude:  claudeDeps{claudelive.Store{DB: store, Emit: emit, EmitStat: stat}, s},
		Grok:    grokDeps{groklive.Store{DB: store, Emit: emit, EmitStat: stat}, l, s},
		Agy:     agyDeps{agylive.Store{DB: store, Emit: emit, EmitStat: stat}, l, s},
		Bases:   claudelive.NewBaselines(),
		AgyLive: &agylive.Live{Compactions: noCompaction{}, Banners: agylive.NewBanners()},
	}
	return sw, s, store
}

func runtimeModel(t *testing.T, store *db.CoreStore, id string) string {
	t.Helper()
	var r *db.Run
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		r, err = db.Fetch[db.Run](context.Background(), q, id)
		return err
	}); err != nil || r == nil {
		t.Fatal(err)
	}
	if r.RuntimeModel == nil {
		return "<nil>"
	}
	return *r.RuntimeModel
}

var botKinds = map[string]string{"rc": "claude", "rg": "grok", "ra": "agy", "rx": "codex", "rmc": "muse-claude"}

func (o *Observer) sweep(t *testing.T, s *src, store *db.CoreStore) {
	t.Helper()
	ctx := context.Background()
	var runs []db.Run
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		runs, err = db.AllActiveRuns(ctx, q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var active []string
	for _, r := range runs {
		active = append(active, r.ID)
	}
	o.Retain(ctx, active)
	for _, r := range runs {
		o.Observe(ctx, r, botKinds[r.ID], s.screens[*r.PaneID])
	}
}

func TestOneObservationDispatchesEachRunByKind(t *testing.T) {
	o, s, store := newObserver(t)
	o.Bases.StartFresh("gone")
	o.sweep(t, s, store)
	for id, want := range map[string]string{"rc": "claude-sonnet-5-5", "rg": "grok-4.7", "ra": "gemini-3.8-flash-high", "rx": "<nil>", "rmc": "claude-sonnet-5-5"} {
		if got := runtimeModel(t, store, id); got != want {
			t.Fatalf("%s runtime_model = %s want %s", id, got, want)
		}
	}
	if o.Bases.Has("gone") {
		t.Fatal("Retain 清掉不在跑的 run")
	}
}

func TestARunWithoutAPaneOrAnUnknownKindIsIgnored(t *testing.T) {
	o, _, store := newObserver(t)
	jobs := &bgjobsobs.Deps{Counts: lcaux.NewBackgroundCounts(portstest.NewFakeClock(0))}
	o.Jobs = jobs
	ctx := context.Background()
	o.Observe(ctx, db.Run{ID: "rc", BotID: "c"}, "claude", claudeScreen)
	o.Observe(ctx, db.Run{ID: "rc", BotID: "c", PaneID: p("pc")}, "opencode", claudeScreen)
	if got := runtimeModel(t, store, "rc"); got != "<nil>" {
		t.Fatalf("沒有 pane 或不認得的 kind 都不動：%s", got)
	}
	if _, ok := jobs.Counts.Known("rc"); ok {
		t.Fatal("也不記背景工作")
	}
}

func TestBackgroundJobsAreRecordedForClaudeCodexAndAgyButNotGrok(t *testing.T) {
	o, s, store := newObserver(t)
	jobs := &bgjobsobs.Deps{Counts: lcaux.NewBackgroundCounts(portstest.NewFakeClock(0))}
	o.Jobs = jobs
	jobs.Counts.Record("gone", 1)
	o.sweep(t, s, store)
	for _, id := range []string{"rc", "rx", "ra"} {
		if _, ok := jobs.Counts.Known(id); !ok {
			t.Fatalf("%s 要記帳", id)
		}
	}
	if _, ok := jobs.Counts.Known("rg"); ok {
		t.Fatal("grok 不記背景工作")
	}
	if _, ok := jobs.Counts.Known("gone"); ok {
		t.Fatal("不在跑的 run 要清掉")
	}
}

func TestRetainForgetsAgyBannerTriesOfFinishedRuns(t *testing.T) {
	o, _, _ := newObserver(t)
	for range agylive.BannerTries {
		o.AgyLive.Banners.Try("gone")
	}
	o.Retain(context.Background(), []string{"ra"})
	if !o.AgyLive.Banners.Try("gone") {
		t.Fatal("結束的 run 的翻橫幅次數要清掉")
	}
}

func p(s string) *string { return &s }

func TestTheGrokScreenIsPassedAsTheHintSoAMatchingRuntimeIsNotReRead(t *testing.T) {
	o, s, store := newObserver(t)
	ctx := context.Background()
	run := db.Run{ID: "rg", BotID: "g", PaneID: p("pg")}
	o.Observe(ctx, run, "grok", grokScreen)
	if s.grokReads != 1 || runtimeModel(t, store, "rg") != "grok-4.7" {
		t.Fatalf("第一次 runtime 未知，鎖內重讀一次：%d", s.grokReads)
	}
	o.Observe(ctx, run, "grok", grokScreen)
	if s.grokReads != 1 {
		t.Fatalf("畫面跟 runtime 一致就不再讀：%d", s.grokReads)
	}
}
