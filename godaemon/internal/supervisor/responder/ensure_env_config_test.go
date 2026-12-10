package responder

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type cfgBot struct {
	id, name, mark string
}

type cfgProject struct {
	id, path, label string
	bots            []cfgBot
}

type noOwned struct{}

func (noOwned) LoadOwned(context.Context) (projection.Owned, error) {
	return projection.NothingOwned{}, nil
}
func (noOwned) OpsAlert(context.Context, string, string, string) {}

type realConfig struct {
	t    *testing.T
	path string
	cfg  *config.Store
	svc  *projection.Service
}

func (r *realConfig) write(ctx context.Context, projects []cfgProject) {
	r.t.Helper()
	text := "[server]\nlisten = '127.0.0.1:7788'\n\n[[identities]]\nname = 'cc0'\nkind = 'claude'\n"
	for _, p := range projects {
		text += fmt.Sprintf("\n[[projects]]\nid = %q\npath = %q\nlabel = %q\nhost = 'local'\n", p.id, p.path, p.label)
		for _, b := range p.bots {
			text += fmt.Sprintf("\n[[projects.bots]]\nid = %q\nname = %q\nkind = 'claude'\nidentity = 'cc0'\n", b.id, b.name)
		}
	}
	if err := os.WriteFile(r.path, []byte(text), 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.open(ctx)
}

func (r *realConfig) open(ctx context.Context) {
	r.t.Helper()
	cfg, err := config.OpenShadowStore(ctx, r.path, localfs.New())
	if err != nil {
		r.t.Fatal(err)
	}
	cfg.SetHooks(configcheck.Hooks{})
	r.cfg = cfg
	r.svc.Config = cfg
	if err := r.svc.ProjectAtStartup(ctx, true); err != nil {
		r.t.Fatal(err)
	}
}

func (r *realConfig) env() ConfigEnv {
	return ConfigEnv{Config: r.svc, Read: r.cfg.Get}
}

func (r *realConfig) projects() []cfgProject {
	r.t.Helper()
	cfg, err := r.cfg.Get()
	if err != nil {
		r.t.Fatal(err)
	}
	var out []cfgProject
	for _, p := range cfg.Projects {
		cp := cfgProject{id: deref(p.ID), path: p.Path, label: p.Label}
		for _, b := range p.Bots {
			cp.bots = append(cp.bots, cfgBot{id: deref(b.ID), name: b.Name, mark: deref(b.CreateRequestID)})
		}
		out = append(out, cp)
	}
	return out
}

func (r *realConfig) responderBots() []cfgBot {
	var out []cfgBot
	for _, p := range r.projects() {
		for _, b := range p.bots {
			if b.mark == RoleSetupMark || b.name == BotName {
				out = append(out, b)
			}
		}
	}
	return out
}

func configEnv(t *testing.T) (EnvDeps, *realConfig, context.Context) {
	t.Helper()
	s, ctx := flowStore(t)
	exec(t, ctx, s, "DELETE FROM bots WHERE id IN ('resp','w1','w2')")
	r := &realConfig{t: t, path: filepath.Join(t.TempDir(), "config.toml"), svc: &projection.Service{Store: s, Owned: noOwned{}}}
	r.write(ctx, []cfgProject{{id: "p", path: "/tmp", label: "p", bots: []cfgBot{{id: "patrol", name: "AGM"}}}})
	return EnvDeps{Store: s, FS: localfs.New(), Projector: r.env(), Emit: func(string, map[string]any) {}, DataDir: t.TempDir(), Port: 7799,
		PersonaDoc: personaDoc, CLI: []byte("#!/bin/sh\n")}, r, ctx
}

func failDeployOnce(t *testing.T, d EnvDeps, ctx context.Context) {
	t.Helper()
	bin := filepath.Join(Dir(d.DataDir), "bin")
	if err := os.MkdirAll(Dir(d.DataDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureEnv(ctx, d, EnvRequest{}); err == nil {
		t.Fatal("前提：做到一半失敗")
	}
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
}

func TestAResponderSetupThatFailedHalfwayCanBeRunAgain(t *testing.T) {
	d, c, ctx := configEnv(t)
	failDeployOnce(t, d, ctx)
	if r, _ := store.GetRole(ctx, d.Store, store.RoleResponder); r.BotID != nil {
		t.Fatal("前提：失敗時角色還沒登記")
	}
	out, err := EnsureEnv(ctx, d, EnvRequest{})
	if err != nil {
		t.Fatalf("再跑一次要能做完：%v", err)
	}
	bots := c.responderBots()
	if len(bots) != 1 || bots[0].id != out.BotID {
		t.Fatalf("接著用上一次寫進去的那一顆，不另外長一顆：%+v", bots)
	}
	if r, _ := store.GetRole(ctx, d.Store, store.RoleResponder); deref(r.BotID) != out.BotID {
		t.Fatalf("角色登記：%v", r.BotID)
	}
}

func TestAHalfMadeResponderIsFoundByItsMarkEvenAfterARename(t *testing.T) {
	d, c, ctx := configEnv(t)
	failDeployOnce(t, d, ctx)
	half := c.responderBots()
	if len(half) != 1 {
		t.Fatalf("config 已寫進協調者：%+v", half)
	}
	if err := c.svc.UpdateAndProject(ctx, func(cfg *config.Config) error {
		for i := range cfg.Projects {
			for j := range cfg.Projects[i].Bots {
				if deref(cfg.Projects[i].Bots[j].ID) == half[0].id {
					cfg.Projects[i].Bots[j].Name = "使用者改的名"
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n := scalar(t, ctx, d.Store, "SELECT COUNT(*) FROM bots WHERE id=? AND name='使用者改的名'", half[0].id); n != 1 {
		t.Fatal("前提：改名也投影進 DB")
	}
	out, err := EnsureEnv(ctx, d, EnvRequest{})
	if err != nil {
		t.Fatalf("改名後重跑要能做完：%v", err)
	}
	if out.BotID != half[0].id {
		t.Fatalf("靠記號找回改名後的那一顆：%s != %s", out.BotID, half[0].id)
	}
	total := 0
	for _, p := range c.projects() {
		total += len(p.bots)
	}
	if total != 2 {
		t.Fatalf("沒有另外長一顆（巡檢＋協調者）：%d", total)
	}
}

func TestTheResponderFoldsIntoTheManagerProjectButKeepsItsOwnDirectory(t *testing.T) {
	d, c, ctx := configEnv(t)
	s := d.Store
	agmDir := filepath.Join(d.DataDir, "supervisor", "AGM")
	for _, dir := range []string{agmDir, Dir(d.DataDir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	agmPath, _ := filepath.EvalSymlinks(agmDir)
	respPath, _ := filepath.EvalSymlinks(Dir(d.DataDir))
	c.write(ctx, []cfgProject{
		{id: "p-agm", path: agmPath, label: "AGM", bots: []cfgBot{{id: "b-agm", name: "AGM"}}},
		{id: "p-resp", path: respPath, label: BotName, bots: []cfgBot{{id: "b-resp", name: BotName}}},
	})
	if err := store.SetEnv(ctx, s, "b-agm", "p-agm", agmPath); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRoleEnv(ctx, s, store.RoleResponder, "b-resp", "p-resp", respPath); err != nil {
		t.Fatal(err)
	}
	var emitted []string
	d.Emit = func(ev string, _ map[string]any) { emitted = append(emitted, ev) }

	got, err := MergeIntoManagerProject(ctx, d)
	if err != nil || deref(got) != "p-agm" {
		t.Fatalf("merge：%v %v", got, err)
	}
	if n := scalar(t, ctx, s, "SELECT COUNT(*) FROM bots WHERE id='b-resp' AND project_id='p-agm' AND deleted_at IS NULL AND cwd=?", respPath); n != 1 {
		t.Fatal("協調者要跟巡檢在同一個專案，是搬家不是重建，cwd 仍是自己的目錄")
	}
	if n := scalar(t, ctx, s, "SELECT COUNT(*) FROM projects WHERE id='p-resp' AND deleted_at IS NOT NULL"); n != 1 {
		t.Fatal("空掉的舊專案不留在側欄")
	}
	if ps := c.projects(); len(ps) != 1 || ps[0].id != "p-agm" || len(ps[0].bots) != 2 {
		t.Fatalf("config 也不該再有那個專案：%+v", ps)
	}
	r, _ := store.GetRole(ctx, s, store.RoleResponder)
	if deref(r.ProjectID) != "p-agm" || deref(r.Cwd) != respPath {
		t.Fatalf("角色表記的還是自己的目錄：%v %v", r.ProjectID, r.Cwd)
	}
	if len(emitted) != 1 || emitted[0] != "bot_changed" {
		t.Fatalf("搬了才通知：%v", emitted)
	}
	before := c.projects()
	if got, err := MergeIntoManagerProject(ctx, d); err != nil || deref(got) != "p-agm" {
		t.Fatalf("可重入：%v %v", got, err)
	}
	if !reflect.DeepEqual(before, c.projects()) || len(emitted) != 1 {
		t.Fatal("第二次什麼都不動、不再通知")
	}
}

func TestWithoutAManagerProjectNothingMoves(t *testing.T) {
	d, c, ctx := configEnv(t)
	s := d.Store
	respPath := filepath.Join(d.DataDir, "resp")
	c.write(ctx, []cfgProject{{id: "p-resp", path: respPath, label: BotName, bots: []cfgBot{{id: "b-resp", name: BotName}}}})
	exec(t, ctx, s, "UPDATE supervisors SET project_id=NULL")
	if err := store.SetRoleEnv(ctx, s, store.RoleResponder, "b-resp", "p-resp", respPath); err != nil {
		t.Fatal(err)
	}
	got, err := MergeIntoManagerProject(ctx, d)
	if err != nil || got != nil {
		t.Fatalf("巡檢沒設定就不搬：%v %v", got, err)
	}
	if n := scalar(t, ctx, s, "SELECT COUNT(*) FROM bots WHERE id='b-resp' AND project_id='p-resp'"); n != 1 || len(c.projects()) != 1 {
		t.Fatal("什麼都不動")
	}
}

func TestMergeWithoutAResponderOrWithAVanishedBotIsANoOp(t *testing.T) {
	d, c, ctx := configEnv(t)
	if got, err := MergeIntoManagerProject(ctx, d); err != nil || got != nil {
		t.Fatalf("沒設定協調者：%v %v", got, err)
	}
	if err := store.SetRoleEnv(ctx, d.Store, store.RoleResponder, "ghost", "p", "/x"); err != nil {
		t.Fatal(err)
	}
	if got, err := MergeIntoManagerProject(ctx, d); err != nil || got != nil {
		t.Fatalf("config 找不到那顆 bot 就當沒設定過：%v %v", got, err)
	}
	if len(c.projects()) != 1 {
		t.Fatal("什麼都不動")
	}
	var typed *ConfigEnv
	x := d
	x.Projector = typed
	if _, err := MergeIntoManagerProject(ctx, x); err != ErrUnwired {
		t.Fatalf("未接線：%v", err)
	}
}

func TestAResponderWhoseDataDirMovedFindsItsOldProjectByTheStoredID(t *testing.T) {
	d, c, ctx := configEnv(t)
	oldPath := t.TempDir()
	c.write(ctx, []cfgProject{
		{id: "p", path: "/tmp", label: "p", bots: []cfgBot{{id: "patrol", name: "AGM"}}},
		{id: "old", path: oldPath, label: BotName},
	})
	exec(t, ctx, d.Store, "UPDATE supervisors SET project_id=NULL")
	if err := store.SetRoleEnv(ctx, d.Store, store.RoleResponder, "ghost", "old", oldPath); err != nil {
		t.Fatal(err)
	}
	exec(t, ctx, d.Store, "UPDATE supervisor_roles SET bot_id=NULL WHERE project_id='old'")
	out, err := EnsureEnv(ctx, d, EnvRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if out.ProjectID != "old" {
		t.Fatalf("資料目錄搬了：用角色表記的舊 project id 找回原專案，不另開一個：%s", out.ProjectID)
	}
	ps := c.projects()
	if len(ps) != 2 || ps[1].id != "old" || len(ps[1].bots) != 1 || ps[1].bots[0].id != out.BotID {
		t.Fatalf("%+v", ps)
	}
}
