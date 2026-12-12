package patrolsetup

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/identityfence"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	BotName       = responder.PatrolBotName
	RoleSetupMark = "agm-role-setup:patrol"
	localHost     = "local"
)

var ErrUnwired = errors.New("patrol setup: 必要的介面未接線，拒絕執行（fail-closed）")

type Deps struct {
	Store      *db.CoreStore
	FS         ports.LocalFS
	Env        responder.ConfigEnv
	Emit       func(event string, payload map[string]any)
	DataDir    string
	Port       int
	PersonaDoc string
	CLI        []byte
}

type Result struct {
	ProjectID string
	BotID     string
	Deployed  responder.Deployed
}

func upstream(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func bad(message string) error { return &ports.LcError{Kind: ports.LcBad, Message: message} }

func Dir(dataDir string) string { return filepath.Join(dataDir, "supervisor", BotName) }

func ModelArg(activeModel string) string {
	return runaux.CanonicalModel("claude", responder.Candidate(activeModel))
}

func EffectivePersona(ctx context.Context, s *db.CoreStore, doc string) (string, bool, error) {
	if s == nil || doc == "" {
		return "", false, ErrUnwired
	}
	embedded := responder.PersonaBody(doc)
	current, err := store.GetOrInit(ctx, s)
	if err != nil {
		return "", false, upstream(err)
	}
	var legacy *string
	if (current.PersonaText == nil || *current.PersonaText == "") && current.BotID != nil {
		var bot *db.Bot
		if err := s.Read(func(q db.CoreConn) error {
			var err error
			bot, err = db.Fetch[db.Bot](ctx, q, *current.BotID)
			return err
		}); err != nil {
			return "", false, upstream(err)
		}
		if bot != nil && bot.Persona != nil && strings.TrimSpace(*bot.Persona) != "" {
			legacy = bot.Persona
		}
	}
	var seeded bool
	if legacy != nil {
		seeded, err = store.SeedPersonaFrom(ctx, s, *legacy, "legacy_bot", embedded)
	} else {
		seeded, err = store.SeedPersonaIfEmpty(ctx, s, embedded)
	}
	if err != nil {
		return "", false, upstream(err)
	}
	sup, err := store.GetOrInit(ctx, s)
	if err != nil {
		return "", false, upstream(err)
	}
	if sup.PersonaText != nil && *sup.PersonaText != "" {
		return *sup.PersonaText, seeded, nil
	}
	return embedded, seeded, nil
}

func (d Deps) wired() bool {
	return d.Store != nil && d.FS != nil && d.Env.Config != nil && d.Env.Read != nil && d.DataDir != "" && d.PersonaDoc != "" && len(d.CLI) > 0
}

func stripRemoteControl(bot *config.BotCfg) {
	if args, ok := responder.WithoutRemoteControl(bot.Args); ok {
		bot.Args = args
	}
}

func EnsureEnv(ctx context.Context, d Deps) (Result, error) {
	if !d.wired() {
		return Result{}, ErrUnwired
	}
	sup, err := store.GetOrInit(ctx, d.Store)
	if err != nil {
		return Result{}, upstream(err)
	}
	dir := Dir(d.DataDir)
	if err := d.FS.MkdirAll(ctx, dir, 0o755); err != nil {
		return Result{}, bad(dir + ": " + err.Error())
	}
	path, err := d.Env.CanonicalPath(dir)
	if err != nil {
		return Result{}, bad(err.Error())
	}
	projectID, botID, persona, err := d.ensureBot(ctx, sup, path)
	if err != nil {
		return Result{}, err
	}
	responderBot, err := responder.ResponderBot(ctx, d.Store)
	if err != nil {
		return Result{}, upstream(err)
	}
	var responderID *string
	if responderBot != nil {
		responderID = &responderBot.ID
	}
	deployed, err := DeployFiles(ctx, d, botID, responderID, persona)
	if err != nil {
		return Result{}, upstream(err)
	}
	if err := store.SetEnv(ctx, d.Store, botID, projectID, deployed.Cwd); err != nil {
		return Result{}, upstream(err)
	}
	return Result{ProjectID: projectID, BotID: botID, Deployed: deployed}, nil
}

func (d Deps) ensureBot(ctx context.Context, sup *store.Supervisor, path string) (projectID, botID, persona string, err error) {
	if release := identityfence.Admit(localHost, "claude", &sup.Identity); release != nil {
		defer release()
	}
	if !d.Env.IdentityConfigured(ctx, localHost, sup.Identity) {
		return "", "", "", ports.NewLcConflict("supervisor identity is not configured on this host", map[string]any{
			"reason": "identity_missing", "identity": sup.Identity,
		})
	}
	freshProject, freshBot := db.NewULID(), db.NewULID()
	persona, seeded, err := EffectivePersona(ctx, d.Store, d.PersonaDoc)
	if err != nil {
		return "", "", "", err
	}
	if seeded {
		slog.Info("seeded the AGM persona from the existing bot or embedded first-install default")
	}
	pick := responder.RoleBotPick{
		ProjectIDs: []*string{sup.ProjectID}, KnownBot: sup.BotID, Mark: RoleSetupMark,
		FreshProject: freshProject, FreshBot: freshBot, Path: path, BotName: BotName,
		Identity: sup.Identity, Model: ModelArg(sup.ActiveModel), Effort: sup.Effort, Persona: persona,
	}
	err = d.Env.Config.UpdateAndProject(ctx, func(cfg *config.Config) error {
		var err error
		projectID, botID, err = responder.EnsureRoleBotIn(cfg, pick, stripRemoteControl)
		return err
	})
	if errors.Is(err, responder.ErrNameTaken) {
		return "", "", "", ports.NewLcConflict("a different bot is already called AGM in the supervisor project", map[string]any{
			"reason": "name_taken", "name": BotName,
		})
	}
	if err != nil {
		return "", "", "", upstream(err)
	}
	return projectID, botID, persona, nil
}

func (d Deps) deployInput(botID string, responderID *string, persona string) responder.DeployInput {
	return responder.DeployInput{
		Dir: Dir(d.DataDir), Port: d.Port, DataDir: d.DataDir, BotID: botID, ResponderID: responderID, Persona: persona, CLI: d.CLI,
	}
}

func DeployFiles(ctx context.Context, d Deps, botID string, responderID *string, persona string) (responder.Deployed, error) {
	return responder.DeployFiles(ctx, d.FS, d.deployInput(botID, responderID, persona))
}

func WriteRuntimeJSON(ctx context.Context, d Deps, botID string, responderID *string) error {
	return responder.WriteRuntimeJSON(ctx, d.FS, d.deployInput(botID, responderID, ""))
}

func ProjectPersona(ctx context.Context, d Deps, botID, text string) error {
	if d.Env.Config == nil {
		return ErrUnwired
	}
	return d.Env.Config.UpdateAndProject(ctx, func(cfg *config.Config) error {
		if !responder.SetPersonaIn(cfg, botID, text) {
			return errors.New("manager bot is missing from config")
		}
		return nil
	})
}

func StripRemoteControlArgs(ctx context.Context, d Deps) (int, error) {
	if d.Store == nil || d.Env.Config == nil || d.Env.Read == nil || d.Emit == nil {
		return 0, ErrUnwired
	}
	var ids []string
	for _, role := range []store.Role{store.RolePatrol, store.RoleResponder} {
		id, err := store.BotForRole(ctx, d.Store, role)
		if err != nil {
			return 0, upstream(err)
		}
		if id != nil {
			ids = append(ids, *id)
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	cfg, err := d.Env.Read()
	if err != nil {
		return 0, upstream(err)
	}
	var stale []string
	for _, p := range cfg.Projects {
		for _, b := range p.Bots {
			if _, found := responder.WithoutRemoteControl(b.Args); found && b.ID != nil && slices.Contains(ids, *b.ID) {
				stale = append(stale, *b.ID)
			}
		}
	}
	if len(stale) == 0 {
		return 0, nil
	}
	if err := d.Env.Config.UpdateAndProject(ctx, func(cfg *config.Config) error {
		for i := range cfg.Projects {
			for j := range cfg.Projects[i].Bots {
				bot := &cfg.Projects[i].Bots[j]
				if bot.ID != nil && slices.Contains(stale, *bot.ID) {
					stripRemoteControl(bot)
				}
			}
		}
		return nil
	}); err != nil {
		return 0, upstream(err)
	}
	for _, id := range stale {
		slog.Info("removed the retired --remote-control argument from the supervisor bot's args (restart to apply)", "bot", id)
		d.Emit("bot_changed", map[string]any{"bot_id": id})
	}
	return len(stale), nil
}
