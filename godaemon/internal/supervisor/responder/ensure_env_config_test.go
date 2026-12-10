package responder

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type cfgBot struct {
	id, name, mark, model string
}

type cfgProject struct {
	id, path, host, label string
	bots                  []cfgBot
}

type configProjector struct {
	t        *testing.T
	s        *db.CoreStore
	mu       sync.Mutex
	projects []cfgProject
	known    map[string]bool
}

func (c *configProjector) IdentityConfigured(_ context.Context, host, identity string) bool {
	return host == "local" && identity == "cc0"
}

func (c *configProjector) CanonicalPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}

func (c *configProjector) EnsureRoleBot(ctx context.Context, pick RoleBotPick) (string, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	pidx := -1
	for _, id := range pick.ProjectIDs {
		if id == nil {
			continue
		}
		for i, p := range c.projects {
			if p.id == *id {
				pidx = i
				break
			}
		}
		if pidx >= 0 {
			break
		}
	}
	if pidx < 0 {
		for i, p := range c.projects {
			if p.path == pick.Path && p.host == "local" {
				pidx = i
				break
			}
		}
	}
	if pidx < 0 {
		c.projects = append(c.projects, cfgProject{id: pick.FreshProject, path: pick.Path, host: "local", label: pick.BotName})
		pidx = len(c.projects) - 1
	}
	proj := &c.projects[pidx]
	bidx := -1
	for i, b := range proj.bots {
		if (pick.KnownBot != nil && b.id == *pick.KnownBot) || (pick.KnownBot == nil && b.mark == pick.Mark) {
			bidx = i
			break
		}
	}
	if bidx < 0 {
		for _, b := range proj.bots {
			if b.name == pick.BotName {
				return "", "", ErrNameTaken
			}
		}
		proj.bots = append(proj.bots, cfgBot{id: pick.FreshBot, name: pick.BotName, mark: pick.Mark})
		bidx = len(proj.bots) - 1
	}
	proj.bots[bidx].model = pick.Model
	projectID, botID := proj.id, proj.bots[bidx].id
	c.project(ctx)
	return projectID, botID, nil
}

func (c *configProjector) MoveBotToProject(ctx context.Context, botID, to, dropEmptyAtPath string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	from, at := -1, -1
	for i, p := range c.projects {
		for j, b := range p.bots {
			if b.id == botID {
				from, at = i, j
			}
		}
	}
	if from < 0 {
		return false, ErrBotMissing
	}
	if c.projects[from].id == to {
		return false, nil
	}
	dst := -1
	for i, p := range c.projects {
		if p.id == to {
			dst = i
		}
	}
	if dst < 0 {
		return false, ErrBotMissing
	}
	bot := c.projects[from].bots[at]
	c.projects[from].bots = append(c.projects[from].bots[:at:at], c.projects[from].bots[at+1:]...)
	c.projects[dst].bots = append(c.projects[dst].bots, bot)
	if len(c.projects[from].bots) == 0 && c.projects[from].path == dropEmptyAtPath {
		c.projects = append(c.projects[:from:from], c.projects[from+1:]...)
	}
	c.project(ctx)
	return true, nil
}

func (c *configProjector) project(ctx context.Context) {
	c.t.Helper()
	now := db.Now()
	live := map[string]bool{}
	for _, p := range c.projects {
		live[p.id] = true
		c.known[p.id] = true
		exec(c.t, ctx, c.s, "INSERT INTO projects (id,path,label,host,created_at) VALUES (?,?,?,?,?) ON CONFLICT(id) DO NOTHING", p.id, p.path, p.label, p.host, now)
		for _, b := range p.bots {
			exec(c.t, ctx, c.s, "INSERT INTO bots (id,project_id,name,kind,identity,hook_token,created_at) VALUES (?,?,?,'claude','cc0',?,?) ON CONFLICT(id) DO UPDATE SET project_id=excluded.project_id, name=excluded.name",
				b.id, p.id, b.name, "tok-"+b.id, now)
		}
	}
	for id := range c.known {
		if !live[id] {
			exec(c.t, ctx, c.s, "UPDATE projects SET deleted_at=COALESCE(deleted_at, ?) WHERE id=?", now, id)
		}
	}
}

func (c *configProjector) responderBots() []cfgBot {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []cfgBot
	for _, p := range c.projects {
		for _, b := range p.bots {
			if b.mark == RoleSetupMark || b.name == BotName {
				out = append(out, b)
			}
		}
	}
	return out
}

func configEnv(t *testing.T) (EnvDeps, *configProjector, context.Context) {
	t.Helper()
	s, ctx := flowStore(t)
	exec(t, ctx, s, "DELETE FROM bots WHERE id='resp'")
	c := &configProjector{t: t, s: s, known: map[string]bool{"p": true},
		projects: []cfgProject{{id: "p", path: "/tmp", host: "local", label: "p", bots: []cfgBot{{id: "patrol", name: "AGM"}}}}}
	return EnvDeps{Store: s, FS: localfs.New(), Projector: c, Emit: func(string, map[string]any) {}, DataDir: t.TempDir(), Port: 7799,
		PersonaDoc: personaDoc, CLI: []byte("#!/bin/sh\n")}, c, ctx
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
	c.mu.Lock()
	for i := range c.projects {
		for j := range c.projects[i].bots {
			if c.projects[i].bots[j].id == half[0].id {
				c.projects[i].bots[j].name = "使用者改的名"
			}
		}
	}
	c.project(ctx)
	c.mu.Unlock()
	out, err := EnsureEnv(ctx, d, EnvRequest{})
	if err != nil {
		t.Fatalf("改名後重跑要能做完：%v", err)
	}
	if out.BotID != half[0].id {
		t.Fatalf("靠記號找回改名後的那一顆：%s != %s", out.BotID, half[0].id)
	}
	total := 0
	for _, p := range c.projects {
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
	c.projects = []cfgProject{
		{id: "p-agm", path: agmPath, host: "local", label: "AGM", bots: []cfgBot{{id: "b-agm", name: "AGM"}}},
		{id: "p-resp", path: respPath, host: "local", label: BotName, bots: []cfgBot{{id: "b-resp", name: BotName}}},
	}
	c.project(ctx)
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
	if len(c.projects) != 1 || c.projects[0].id != "p-agm" || len(c.projects[0].bots) != 2 {
		t.Fatalf("config 也不該再有那個專案：%+v", c.projects)
	}
	r, _ := store.GetRole(ctx, s, store.RoleResponder)
	if deref(r.ProjectID) != "p-agm" || deref(r.Cwd) != respPath {
		t.Fatalf("角色表記的還是自己的目錄：%v %v", r.ProjectID, r.Cwd)
	}
	if len(emitted) != 1 || emitted[0] != "bot_changed" {
		t.Fatalf("搬了才通知：%v", emitted)
	}
	before := append([]cfgProject(nil), c.projects...)
	if got, err := MergeIntoManagerProject(ctx, d); err != nil || deref(got) != "p-agm" {
		t.Fatalf("可重入：%v %v", got, err)
	}
	if !reflect.DeepEqual(before, c.projects) || len(emitted) != 1 {
		t.Fatal("第二次什麼都不動、不再通知")
	}
}

func TestWithoutAManagerProjectNothingMoves(t *testing.T) {
	d, c, ctx := configEnv(t)
	s := d.Store
	respPath := filepath.Join(d.DataDir, "resp")
	c.projects = []cfgProject{{id: "p-resp", path: respPath, host: "local", label: BotName, bots: []cfgBot{{id: "b-resp", name: BotName}}}}
	c.project(ctx)
	exec(t, ctx, s, "UPDATE supervisors SET project_id=NULL")
	if err := store.SetRoleEnv(ctx, s, store.RoleResponder, "b-resp", "p-resp", respPath); err != nil {
		t.Fatal(err)
	}
	got, err := MergeIntoManagerProject(ctx, d)
	if err != nil || got != nil {
		t.Fatalf("巡檢沒設定就不搬：%v %v", got, err)
	}
	if n := scalar(t, ctx, s, "SELECT COUNT(*) FROM bots WHERE id='b-resp' AND project_id='p-resp'"); n != 1 || len(c.projects) != 1 {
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
	if len(c.projects) != 1 {
		t.Fatal("什麼都不動")
	}
	var typed *configProjector
	x := d
	x.Projector = typed
	if _, err := MergeIntoManagerProject(ctx, x); err != ErrUnwired {
		t.Fatalf("未接線：%v", err)
	}
}
