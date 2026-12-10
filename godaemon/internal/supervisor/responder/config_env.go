package responder

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type ConfigUpdater interface {
	UpdateAndProject(ctx context.Context, edit func(*config.Config) error) error
}

type ConfigEnv struct {
	Config ConfigUpdater
	Read   func() (config.Config, error)
	Shell  func(host string) ([]tools.Identity, bool)
}

var _ EnvProjector = ConfigEnv{}

func (e ConfigEnv) IdentityConfigured(_ context.Context, host, identity string) bool {
	cfg, err := e.Read()
	if err != nil {
		return false
	}
	var shell []tools.Identity
	known := false
	if e.Shell != nil {
		shell, known = e.Shell(host)
	}
	_, ok := tools.IdentityForHost(tools.IdentitiesForHost(cfg.Identities, host, shell, known), identity)
	return ok
}

func (ConfigEnv) CanonicalPath(path string) (string, error) { return config.CanonicalPath(path) }

func (e ConfigEnv) EnsureRoleBot(ctx context.Context, pick RoleBotPick) (string, string, error) {
	var projectID, botID string
	err := e.Config.UpdateAndProject(ctx, func(cfg *config.Config) error {
		var err error
		projectID, botID, err = EnsureRoleBotIn(cfg, pick, func(b *config.BotCfg) { b.Args = []string{} })
		return err
	})
	if err != nil {
		return "", "", err
	}
	return projectID, botID, nil
}

func (e ConfigEnv) MoveBotToProject(ctx context.Context, botID, to, dropEmptyAtPath string) (bool, error) {
	moved := false
	err := e.Config.UpdateAndProject(ctx, func(cfg *config.Config) error {
		var err error
		moved, err = MoveBotIn(cfg, botID, to, dropEmptyAtPath)
		return err
	})
	return moved, err
}

func str(s string) *string { return &s }

func is(p *string, s string) bool { return p != nil && *p == s }

func EnsureRoleBotIn(cfg *config.Config, pick RoleBotPick, args func(*config.BotCfg)) (string, string, error) {
	pidx := -1
	for _, id := range pick.ProjectIDs {
		if id == nil {
			continue
		}
		for i := range cfg.Projects {
			if is(cfg.Projects[i].ID, *id) {
				pidx = i
				break
			}
		}
		if pidx >= 0 {
			break
		}
	}
	if pidx < 0 {
		for i, p := range cfg.Projects {
			if p.Path == pick.Path && p.HostOrDefault() == "local" {
				pidx = i
				break
			}
		}
	}
	if pidx < 0 {
		p := config.NewProject(pick.Path, pick.BotName)
		p.ID = str(pick.FreshProject)
		p.Bots = []config.BotCfg{}
		cfg.Projects = append(cfg.Projects, p)
		pidx = len(cfg.Projects) - 1
	}
	proj := &cfg.Projects[pidx]
	if proj.ID == nil {
		proj.ID = str(pick.FreshProject)
	}
	bidx := -1
	for i, b := range proj.Bots {
		if (pick.KnownBot != nil && is(b.ID, *pick.KnownBot)) || (pick.KnownBot == nil && is(b.CreateRequestID, pick.Mark)) {
			bidx = i
			break
		}
	}
	if bidx < 0 {
		for _, b := range proj.Bots {
			if b.Name == pick.BotName {
				return "", "", ErrNameTaken
			}
		}
		b := config.NewBot(pick.BotName, "claude")
		b.ID = str(pick.FreshBot)
		b.Args = []string{}
		b.CreateRequestID = str(pick.Mark)
		proj.Bots = append(proj.Bots, b)
		bidx = len(proj.Bots) - 1
	}
	bot := &proj.Bots[bidx]
	if bot.ID == nil {
		bot.ID = str(pick.FreshBot)
	}
	bot.Kind = "claude"
	bot.Model, bot.Effort, bot.Identity, bot.Persona = str(pick.Model), str(pick.Effort), str(pick.Identity), str(pick.Persona)
	args(bot)
	bot.Autostart = false
	bot.InjectHooks = true
	return *proj.ID, *bot.ID, nil
}

func MoveBotIn(cfg *config.Config, botID, to, dropEmptyAtPath string) (bool, error) {
	from, at := -1, -1
	for i, p := range cfg.Projects {
		for j, b := range p.Bots {
			if from < 0 && is(b.ID, botID) {
				from, at = i, j
			}
		}
	}
	if from < 0 {
		return false, ErrBotMissing
	}
	if is(cfg.Projects[from].ID, to) {
		return false, nil
	}
	dst := -1
	for i, p := range cfg.Projects {
		if dst < 0 && is(p.ID, to) {
			dst = i
		}
	}
	if dst < 0 {
		return false, ErrBotMissing
	}
	bot := cfg.Projects[from].Bots[at]
	cfg.Projects[from].Bots = append(cfg.Projects[from].Bots[:at:at], cfg.Projects[from].Bots[at+1:]...)
	cfg.Projects[dst].Bots = append(cfg.Projects[dst].Bots, bot)
	if len(cfg.Projects[from].Bots) == 0 && cfg.Projects[from].Path == dropEmptyAtPath {
		cfg.Projects = append(cfg.Projects[:from:from], cfg.Projects[from+1:]...)
	}
	return true, nil
}
