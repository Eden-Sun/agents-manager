package core

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type droppingConfig struct {
	*fakeConfig
	drop  context.CancelFunc
	store *db.CoreStore
}

func (c droppingConfig) CreateProject(ctx context.Context, p NewProjectCfg) error {
	c.drop()
	return c.fakeConfig.CreateProject(ctx, p)
}

func (c droppingConfig) PatchProject(ctx context.Context, id string, p ProjectPatch) error {
	c.drop()
	return c.fakeConfig.PatchProject(ctx, id, p)
}

func (c droppingConfig) PatchBot(ctx context.Context, id string, p BotPatch) error {
	c.drop()
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.fakeConfig.PatchBot(ctx, id, p)
}

func (c droppingConfig) CreateBot(ctx context.Context, pid string, b NewBotCfg) (CreatedBot, error) {
	out, err := c.fakeConfig.CreateBot(ctx, pid, b)
	if err == nil {
		err = execSQL(context.Background(), c.store, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES(?,?,?,?,'t','t')", b.ID, pid, "hired", b.Kind)
	}
	c.drop()
	return out, err
}

type ctxHooks struct {
	*fakeHooks
	errs []error
}

func (h *ctxHooks) DetectGitHub(ctx context.Context, _ string) { h.errs = append(h.errs, ctx.Err()) }

func (h *ctxHooks) WithdrawDisabledSpecialists(ctx context.Context, _ string) {
	h.errs = append(h.errs, ctx.Err())
}

type ctxRelocator struct {
	*fakeRelocator
	errs []error
}

func (r *ctxRelocator) RewriteDB(ctx context.Context, _ string, _ Relocation) error {
	r.errs = append(r.errs, ctx.Err())
	return r.rewrite
}

func TestAProjectPatchFinishesAfterTheCallerLeavesOnceTheConfigIsWritten(t *testing.T) {
	e := newCoreEnv(t)
	ctx, drop := context.WithCancel(context.Background())
	defer drop()
	hooks, reloc := &ctxHooks{fakeHooks: e.hooks}, &ctxRelocator{fakeRelocator: e.reloc}
	e.rt.Config, e.rt.Projects, e.rt.Relocator = droppingConfig{e.cfg, drop, e.rt.Store}, hooks, reloc
	out, err := e.callCtx(ctx, user, patchProject, http.MethodPatch, "/api/projects/p1", `{"path":"/new","specialist_dispatch":false}`)
	if err != nil || out["project_id"] != "p1" || ctx.Err() == nil {
		t.Fatalf("%v %v", out, err)
	}
	if len(reloc.errs) != 1 || reloc.errs[0] != nil || len(hooks.errs) != 1 || hooks.errs[0] != nil || len(e.cfg.restored) != 0 || e.reloc.released != 1 {
		t.Fatalf("rewrite %v, hooks %v, restored %v, released %d", reloc.errs, hooks.errs, e.cfg.restored, e.reloc.released)
	}
}

func TestACallerWhoIsAlreadyGoneChangesNothing(t *testing.T) {
	e := newCoreEnv(t)
	ctx, drop := context.WithCancel(context.Background())
	e.rt.Relocator = leavingRelocator{e.reloc, drop}
	_, err := e.callCtx(ctx, user, patchProject, http.MethodPatch, "/api/projects/p1", `{"path":"/new"}`)
	if !errors.Is(err, context.Canceled) || len(e.cfg.patches) != 0 || e.reloc.released != 1 {
		t.Fatalf("%v, patches %v, released %d", err, e.cfg.patches, e.reloc.released)
	}
}

type leavingRelocator struct {
	*fakeRelocator
	drop context.CancelFunc
}

func (r leavingRelocator) Prepare(ctx context.Context, id, raw string) (*Relocation, error) {
	out, err := r.fakeRelocator.Prepare(ctx, id, raw)
	r.drop()
	return out, err
}

func TestANewProjectIsStillCheckedForGitHubAfterTheCallerLeaves(t *testing.T) {
	e := newCoreEnv(t)
	ctx, drop := context.WithCancel(context.Background())
	defer drop()
	hooks := &ctxHooks{fakeHooks: e.hooks}
	e.rt.Config, e.rt.Projects = createsRow{droppingConfig{e.cfg, drop, e.rt.Store}, e}, hooks
	if _, err := e.callCtx(ctx, user, postProject, http.MethodPost, "/api/projects", `{"path":"`+t.TempDir()+`"}`); err != nil {
		t.Fatal(err)
	}
	if len(hooks.errs) != 1 || hooks.errs[0] != nil {
		t.Fatalf("github detection %v", hooks.errs)
	}
}

type createsRow struct {
	droppingConfig
	e *coreEnv
}

func (c createsRow) CreateProject(ctx context.Context, p NewProjectCfg) error {
	if err := execSQL(context.Background(), c.e.rt.Store, "INSERT INTO projects(id,path,label,host,created_at) VALUES(?,?,?,?,?)", p.ID, p.Path, p.Label, p.Host, db.Now()); err != nil {
		return err
	}
	return c.droppingConfig.CreateProject(ctx, p)
}

func TestSettleKeepsTheDeadlineButNotTheCancellation(t *testing.T) {
	at := time.Now().Add(time.Hour)
	ctx, drop := context.WithDeadline(context.Background(), at)
	out, done, err := settle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	drop()
	if got, ok := out.Deadline(); !ok || !got.Equal(at) || out.Err() != nil {
		t.Fatalf("%v %v %v", got, ok, out.Err())
	}
}

type ctxPatching struct {
	*fakePatching
	errs []error
}

func (p *ctxPatching) ApplyLiveInterrupting(ctx context.Context, id string, fields []string, baseline, target string) (LiveOutcome, bool) {
	p.errs = append(p.errs, ctx.Err())
	return p.fakePatching.ApplyLiveInterrupting(ctx, id, fields, baseline, target)
}

func TestABotPatchIsStillAppliedToTheRunningBotAfterTheCallerLeaves(t *testing.T) {
	e := newCoreEnv(t)
	e.bot("b-live", "live", "tok")
	if err := execSQL(context.Background(), e.rt.Store, "INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES('r-live','b-live','running','idle','t')"); err != nil {
		t.Fatal(err)
	}
	ctx, drop := context.WithCancel(context.Background())
	defer drop()
	live := &ctxPatching{fakePatching: e.patch}
	e.rt.Config, e.rt.Patching = droppingConfig{e.cfg, drop, e.rt.Store}, live
	if _, err := e.callCtx(ctx, user, patchBotRoute, http.MethodPatch, "/api/bots/b-live", `{"model":"opus"}`); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil || len(live.errs) != 1 || live.errs[0] != nil || len(e.cfg.botPatches) != 1 {
		t.Fatalf("live apply %v, patches %v", live.errs, e.cfg.botPatches)
	}
}

func TestAHiredMemberGetsItsRoleInTheWriteThatCreatesIt(t *testing.T) {
	e := newCoreEnv(t)
	if err := execSQL(context.Background(), e.rt.Store, "UPDATE projects SET mode='expert' WHERE id='p1'"); err != nil {
		t.Fatal(err)
	}
	ctx, drop := context.WithCancel(context.Background())
	defer drop()
	e.rt.Config = droppingConfig{e.cfg, drop, e.rt.Store}
	out, err := e.callCtx(ctx, user, postMember, http.MethodPost, "/api/projects/p1/members", `{"name":"hired","kind":"claude","role":"specialist","track":"go"}`)
	if err != nil || out["role"] != "specialist" || len(e.cfg.botPatches) != 0 || len(e.cfg.bots) != 1 {
		t.Fatalf("%v %v, patches %+v", out, err, e.cfg.botPatches)
	}
	if b := e.cfg.bots[0]; strOr(b.Role) != "specialist" || strOr(b.Track) != "go" {
		t.Fatalf("created %+v", b.NewBotCfg)
	}
}
