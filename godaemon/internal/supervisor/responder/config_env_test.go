package responder

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func proj(id *string, path, host string, bots ...config.BotCfg) config.ProjectCfg {
	p := config.NewProject(path, "l")
	p.ID, p.Host, p.Bots = id, &host, append([]config.BotCfg{}, bots...)
	return p
}

func bot(id *string, name string, mark *string) config.BotCfg {
	b := config.NewBot(name, "codex")
	b.ID, b.CreateRequestID, b.Autostart, b.InjectHooks, b.Args = id, mark, true, false, []string{"--x"}
	return b
}

func pick(over func(*RoleBotPick)) RoleBotPick {
	p := RoleBotPick{Mark: "mark", FreshProject: "fp", FreshBot: "fb", Path: "/r", BotName: BotName,
		Identity: "cc1", Model: "opus", Effort: "high", Persona: "you"}
	if over != nil {
		over(&p)
	}
	return p
}

func noArgs(b *config.BotCfg) { b.Args = []string{} }

func TestIdentityConfiguredReadsConfigShellAndFailsClosed(t *testing.T) {
	cfg := config.Config{Identities: []config.IdentityCfg{{Name: "cc1", Kind: "claude"}}}
	e := ConfigEnv{Read: func() (config.Config, error) { return cfg, nil }}
	if !e.IdentityConfigured(context.Background(), "local", "cc1") || e.IdentityConfigured(context.Background(), "local", "cc9") {
		t.Fatal("config identities")
	}
	e.Shell = func(host string) ([]tools.Identity, bool) {
		return []tools.Identity{{Name: "cc9", Kind: "claude"}}, host == "local"
	}
	if !e.IdentityConfigured(context.Background(), "local", "cc9") {
		t.Fatal("shell-detected identity")
	}
	e.Read = func() (config.Config, error) { return cfg, errors.New("unreadable") }
	if e.IdentityConfigured(context.Background(), "local", "cc1") {
		t.Fatal("an unreadable config is not a configured identity")
	}
}

func TestEnsureRoleBotPicksTheProjectInOrder(t *testing.T) {
	cfg := config.Config{Projects: []config.ProjectCfg{
		proj(sp("a"), "/r", "remote"),
		proj(sp("b"), "/r", "local"),
		proj(sp("c"), "/c", "local"),
	}}
	pid, _, err := EnsureRoleBotIn(&cfg, pick(func(p *RoleBotPick) { p.ProjectIDs = []*string{nil, sp("zz"), sp("c"), sp("b")} }), noArgs)
	if err != nil || pid != "c" || len(cfg.Projects[2].Bots) != 1 {
		t.Fatal("the first listed id that exists wins, nil and unknown ids are skipped", pid, err)
	}
	pid, _, err = EnsureRoleBotIn(&cfg, pick(func(p *RoleBotPick) { p.Mark = "m2"; p.BotName = "other" }), noArgs)
	if err != nil || pid != "b" {
		t.Fatal("no id: the local project at the same path, not the remote one", pid, err)
	}
}

func TestEnsureRoleBotCreatesAProjectAndFillsAMissingID(t *testing.T) {
	cfg := config.Config{Projects: []config.ProjectCfg{proj(nil, "/r", "local")}}
	pid, bid, err := EnsureRoleBotIn(&cfg, pick(nil), noArgs)
	if err != nil || pid != "fp" || bid != "fb" || *cfg.Projects[0].ID != "fp" || len(cfg.Projects) != 1 {
		t.Fatal("an id-less project at the path is adopted and given the fresh id", pid, bid, err)
	}
	cfg = config.Config{}
	pid, _, err = EnsureRoleBotIn(&cfg, pick(nil), noArgs)
	if err != nil || pid != "fp" || len(cfg.Projects) != 1 {
		t.Fatal(pid, err)
	}
	p := cfg.Projects[0]
	if p.Path != "/r" || p.Label != BotName || p.HostOrDefault() != "local" || p.ModeOrDefault() != "parent_child" || !p.SpecialistDispatch {
		t.Fatalf("new project defaults: %+v", p)
	}
}

func TestEnsureRoleBotFindsTheBotByIDOrMarkAndRefusesATakenName(t *testing.T) {
	base := func() config.Config {
		return config.Config{Projects: []config.ProjectCfg{proj(sp("p"), "/r", "local",
			bot(sp("x"), "x", nil), bot(sp("byid"), "renamed", nil), bot(nil, "marked", sp("mark")))}}
	}
	cfg := base()
	_, bid, err := EnsureRoleBotIn(&cfg, pick(func(p *RoleBotPick) { p.KnownBot = sp("byid") }), noArgs)
	if err != nil || bid != "byid" || len(cfg.Projects[0].Bots) != 3 {
		t.Fatal("known id", bid, err)
	}
	cfg = base()
	_, bid, err = EnsureRoleBotIn(&cfg, pick(nil), noArgs)
	if err != nil || bid != "fb" || *cfg.Projects[0].Bots[2].ID != "fb" || len(cfg.Projects[0].Bots) != 3 {
		t.Fatal("no known id: the marked bot, given the fresh id", bid, err)
	}
	cfg = base()
	_, bid, err = EnsureRoleBotIn(&cfg, pick(func(p *RoleBotPick) { p.KnownBot = sp("gone") }), noArgs)
	if err != nil || bid != "fb" || len(cfg.Projects[0].Bots) != 4 {
		t.Fatal("a known id that vanished does not fall back to the mark", bid, err)
	}
	cfg = base()
	before := len(cfg.Projects[0].Bots)
	if _, _, err := EnsureRoleBotIn(&cfg, pick(func(p *RoleBotPick) { p.Mark = "other"; p.BotName = "x" }), noArgs); !errors.Is(err, ErrNameTaken) || len(cfg.Projects[0].Bots) != before {
		t.Fatal(err)
	}
}

func TestEnsureRoleBotWritesTheRoleFields(t *testing.T) {
	cfg := config.Config{Projects: []config.ProjectCfg{proj(sp("p"), "/r", "local", bot(sp("old"), "n", nil))}}
	if _, _, err := EnsureRoleBotIn(&cfg, pick(func(p *RoleBotPick) { p.KnownBot = sp("old") }), noArgs); err != nil {
		t.Fatal(err)
	}
	b := cfg.Projects[0].Bots[0]
	if b.Kind != "claude" || *b.Model != "opus" || *b.Effort != "high" || *b.Identity != "cc1" || *b.Persona != "you" ||
		b.Autostart || !b.InjectHooks || !reflect.DeepEqual(b.Args, []string{}) || b.Name != "n" {
		t.Fatalf("existing bot: %+v", b)
	}
	cfg = config.Config{}
	if _, _, err := EnsureRoleBotIn(&cfg, pick(nil), func(b *config.BotCfg) { b.Args = []string{"--role"} }); err != nil {
		t.Fatal(err)
	}
	n := cfg.Projects[0].Bots[0]
	if n.Name != BotName || n.Kind != "claude" || *n.CreateRequestID != "mark" || !n.ManagerUse || !n.AutoApprove || !n.InjectHooks || n.Autostart ||
		!reflect.DeepEqual(n.Args, []string{"--role"}) {
		t.Fatalf("new bot: %+v", n)
	}
}

func TestMoveBotIn(t *testing.T) {
	base := func(srcPath string, extra ...config.BotCfg) config.Config {
		return config.Config{Projects: []config.ProjectCfg{
			proj(sp("dst"), "/d", "local", bot(sp("m"), "m", nil)),
			proj(sp("src"), srcPath, "local", append([]config.BotCfg{bot(sp("r"), "r", nil)}, extra...)...),
		}}
	}
	cfg := base("/s")
	if moved, err := MoveBotIn(&cfg, "r", "dst", "/s"); err != nil || !moved || len(cfg.Projects) != 1 || len(cfg.Projects[0].Bots) != 2 || *cfg.Projects[0].Bots[1].ID != "r" {
		t.Fatalf("moved and the emptied project at the path is dropped: %v %+v", err, cfg.Projects)
	}
	cfg = base("/elsewhere")
	if moved, err := MoveBotIn(&cfg, "r", "dst", "/s"); err != nil || !moved || len(cfg.Projects) != 2 || len(cfg.Projects[1].Bots) != 0 {
		t.Fatal("an emptied project at another path stays", err)
	}
	cfg = base("/s", bot(sp("keep"), "keep", nil))
	if moved, err := MoveBotIn(&cfg, "r", "dst", "/s"); err != nil || !moved || len(cfg.Projects) != 2 || *cfg.Projects[1].Bots[0].ID != "keep" {
		t.Fatal("a project that still has bots stays", err)
	}
	cfg = base("/s")
	if moved, err := MoveBotIn(&cfg, "m", "dst", "/d"); err != nil || moved || len(cfg.Projects) != 2 {
		t.Fatal("already there: nothing moves", moved, err)
	}
	cfg = base("/s")
	before := base("/s")
	if _, err := MoveBotIn(&cfg, "r", "nowhere", "/s"); !errors.Is(err, ErrBotMissing) || !reflect.DeepEqual(cfg, before) {
		t.Fatal("a missing target project changes nothing", err)
	}
	if _, err := MoveBotIn(&cfg, "ghost", "dst", "/s"); !errors.Is(err, ErrBotMissing) {
		t.Fatal(err)
	}
}

func TestEnsureRoleBotStopsAtTheFirstMatchEvenAtIndexZero(t *testing.T) {
	cfg := config.Config{Projects: []config.ProjectCfg{
		proj(sp("first"), "/f", "local"),
		proj(sp("second"), "/s", "local"),
		proj(sp("same-path"), "/r", "local"),
	}}
	pid, _, err := EnsureRoleBotIn(&cfg, pick(func(p *RoleBotPick) { p.ProjectIDs = []*string{sp("first"), sp("second")} }), noArgs)
	if err != nil || pid != "first" || len(cfg.Projects[0].Bots) != 1 || len(cfg.Projects[2].Bots) != 0 {
		t.Fatal("the project at index 0 is a match, not a miss", pid, err)
	}
}

type refusingUpdater struct{ err error }

func (r refusingUpdater) UpdateAndProject(_ context.Context, edit func(*config.Config) error) error {
	cfg := config.Config{}
	if err := edit(&cfg); err != nil {
		return err
	}
	return r.err
}

func TestARefusedProjectionHandsBackNoIDs(t *testing.T) {
	refused := errors.New("projection refused")
	e := ConfigEnv{Config: refusingUpdater{err: refused}}
	pid, bid, err := e.EnsureRoleBot(context.Background(), pick(nil))
	if !errors.Is(err, refused) || pid != "" || bid != "" {
		t.Fatal("ids from an edit that was never written must not leak", pid, bid, err)
	}
}
