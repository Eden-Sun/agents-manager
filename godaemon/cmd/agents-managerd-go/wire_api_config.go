package main

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudechrome"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projectrelocate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type apiConfigWriter struct{ c *core }

var _ apicore.ConfigWriter = apiConfigWriter{}

func (a apiConfigWriter) service() (*projection.Service, error) {
	if a.c == nil || a.c.hosts.project == nil {
		return nil, apiPortMissing("projection.Service")
	}
	return a.c.hosts.project, nil
}

func convertConfigErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, config.ErrConfigChangedOnDisk) {
		return err
	}
	var refused *projection.ProjectionRefused
	if errors.As(err, &refused) {
		return &apicore.ProjectionRefused{Detail: refused.Detail, Bots: refused.Bots, Projects: refused.Projects}
	}
	var notIn *projection.NotInConfig
	if errors.As(err, &notIn) {
		return &apicore.NotInConfig{Message: notIn.Error()}
	}
	var delRefused *projection.DeleteRefused
	if errors.As(err, &delRefused) {
		return &apicore.DeleteRefused{Message: delRefused.Error()}
	}
	var invalid *configcheck.Invalid
	if errors.As(err, &invalid) {
		return &apicore.ConfigInvalid{Message: invalid.Error()}
	}
	return err
}

func cloneStrPtr(v *string) *string {
	if v == nil {
		return nil
	}
	s := *v
	return &s
}

func filteredStrPtr(v *string) *string {
	if v == nil || strings.TrimSpace(*v) == "" {
		return nil
	}
	s := *v
	return &s
}

func trimmedStrPtr(v *string) *string {
	if v == nil {
		return nil
	}
	if t := strings.TrimSpace(*v); t != "" {
		return &t
	}
	return nil
}

func runtimeSettingsMap(s runtimepolicy.RuntimeSettings) map[string]any {
	out := map[string]any{}
	if s.ContextTokens != nil {
		out["context_tokens"] = *s.ContextTokens
	}
	if s.KeepWarm != nil {
		out["keep_warm"] = *s.KeepWarm
	}
	if s.KeepWarmAfterMin != nil {
		out["keep_warm_after_min"] = *s.KeepWarmAfterMin
	}
	if s.HotCompactAfterMin != nil {
		out["hot_compact_after_min"] = *s.HotCompactAfterMin
	}
	if s.HotCompactMinPct != nil {
		out["hot_compact_min_pct"] = *s.HotCompactMinPct
	}
	if s.KeepWarmRounds != nil {
		out["keep_warm_rounds"] = *s.KeepWarmRounds
	}
	if s.WebSearch != nil {
		out["web_search"] = *s.WebSearch
	}
	if s.WebFetch != nil {
		out["web_fetch"] = *s.WebFetch
	}
	return out
}

func rolePolicyMap(m *map[string]runtimepolicy.RuntimeSettings) map[string]any {
	out := make(map[string]any, len(*m))
	for role, s := range *m {
		out[role] = runtimeSettingsMap(s)
	}
	return out
}

func rewriteAgents(cfg *config.Config, keys []string, old, new, home string) {
	for _, key := range keys {
		files, ok := cfg.Agents.Projects[key]
		if !ok {
			continue
		}
		for i, p := range files {
			if next, changed := projectrelocate.RewriteMDPath(p, old, new, home); changed {
				files[i] = next
			}
		}
		cfg.Agents.Projects[key] = files
	}
}

func projectHost(p *config.ProjectCfg) string {
	if p.Host != nil {
		return *p.Host
	}
	return "local"
}

func findProject(cfg *config.Config, projectID string) *config.ProjectCfg {
	for i := range cfg.Projects {
		if id := cfg.Projects[i].ID; id != nil && *id == projectID {
			return &cfg.Projects[i]
		}
	}
	return nil
}

func (a apiConfigWriter) CreateProject(ctx context.Context, in apicore.NewProjectCfg) error {
	svc, err := a.service()
	if err != nil {
		return err
	}
	host := in.Host
	if host == "" {
		host = "local"
	}
	id := in.ID
	return convertConfigErr(svc.UpdateAndProject(ctx, func(cfg *config.Config) error {
		for i := range cfg.Projects {
			if cfg.Projects[i].Path == in.Path && projectHost(&cfg.Projects[i]) == host {
				return apicore.ErrDuplicateProject
			}
		}
		p := config.NewProject(in.Path, in.Label)
		p.ID = &id
		h := host
		p.Host = &h
		p.Bots = []config.BotCfg{}
		cfg.Projects = append(cfg.Projects, p)
		return nil
	}))
}

func (a apiConfigWriter) PatchProject(ctx context.Context, projectID string, patch apicore.ProjectPatch) error {
	svc, err := a.service()
	if err != nil {
		return err
	}
	return convertConfigErr(svc.UpdateAndProject(ctx, func(cfg *config.Config) error {
		p := findProject(cfg, projectID)
		if p == nil {
			return apicore.ErrNoProject
		}
		if patch.Precondition != nil {
			if err := patch.Precondition(ctx); err != nil {
				return err
			}
		}
		if r := patch.Relocate; r != nil && strings.TrimRight(p.Path, "/") != r.New {
			rewriteAgents(cfg, []string{projectID, r.Label}, r.Old, r.New, r.Home)
		}
		if patch.ManagerBotID != nil {
			manager := *patch.ManagerBotID
			found := false
			for j := range p.Bots {
				if id := p.Bots[j].ID; id != nil && *id == manager {
					found = true
					break
				}
			}
			if !found {
				return errors.New("manager must be a project bot")
			}
			mgr := "manager"
			for j := range p.Bots {
				if id := p.Bots[j].ID; id != nil && *id == manager {
					p.Bots[j].Role = &mgr
				} else if p.Bots[j].Role != nil && *p.Bots[j].Role == "manager" {
					p.Bots[j].Role = nil
				}
			}
		}
		if patch.Mode != nil {
			p.Mode = cloneStrPtr(patch.Mode)
		}
		if patch.Label != nil {
			p.Label = *patch.Label
		}
		if patch.HandedOffTo != nil {
			p.HandedOffTo = cloneStrPtr(*patch.HandedOffTo)
		}
		if patch.RolePolicy != nil {
			p.RolePolicy = rolePolicyMap(patch.RolePolicy)
		}
		if patch.Deputy != nil {
			if *patch.Deputy == nil {
				p.Deputy = nil
			} else {
				p.Deputy = &config.DeputyCfg{BotID: (**patch.Deputy).BotID, AfterSec: (**patch.Deputy).AfterSec}
			}
		}
		if patch.SpecialistDispatch != nil {
			p.SpecialistDispatch = *patch.SpecialistDispatch
		}
		if patch.WorkMode != nil {
			p.WorkMode = *patch.WorkMode
		}
		if patch.Mode != nil && *patch.Mode != "expert" {
			p.WorkMode = false
		}
		if r := patch.Relocate; r != nil {
			p.Path = r.New
		}
		return nil
	}))
}

func (a apiConfigWriter) RestoreProjectPath(ctx context.Context, projectID string, r apicore.Relocation) error {
	svc, err := a.service()
	if err != nil {
		return err
	}
	return convertConfigErr(svc.UpdateAndProject(ctx, func(cfg *config.Config) error {
		p := findProject(cfg, projectID)
		if p != nil && strings.TrimRight(p.Path, "/") == r.Old {
			return nil
		}
		rewriteAgents(cfg, []string{projectID, r.Label}, r.New, r.Old, r.Home)
		if p != nil {
			p.Path = r.Old
		}
		return nil
	}))
}

func (a apiConfigWriter) DeleteProject(ctx context.Context, projectID string, held map[string]bool) error {
	svc, err := a.service()
	if err != nil {
		return err
	}
	_, err = svc.DeleteFromConfig(ctx, projection.DeleteProject(projectID, held))
	return convertConfigErr(err)
}

func (a apiConfigWriter) DeleteBot(ctx context.Context, botID string) error {
	svc, err := a.service()
	if err != nil {
		return err
	}
	_, err = svc.DeleteFromConfig(ctx, projection.DeleteBot(botID))
	return convertConfigErr(err)
}

type botEntryJSON struct {
	ID                *string           `json:"id,omitempty"`
	Name              string            `json:"name"`
	Kind              string            `json:"kind"`
	Role              *string           `json:"role,omitempty"`
	Track             *string           `json:"track,omitempty"`
	RuntimeOverride   *map[string]any   `json:"runtime_override,omitempty"`
	ManagerUse        bool              `json:"manager_use"`
	Model             *string           `json:"model,omitempty"`
	Effort            *string           `json:"effort,omitempty"`
	Fast              bool              `json:"fast,omitempty"`
	Persona           *string           `json:"persona,omitempty"`
	Args              []string          `json:"args"`
	Autostart         bool              `json:"autostart"`
	InjectHooks       bool              `json:"inject_hooks"`
	AutoApprove       bool              `json:"auto_approve"`
	Identity          *string           `json:"identity,omitempty"`
	Env               map[string]string `json:"env,omitempty"`
	HerdrSession      *string           `json:"herdr_session,omitempty"`
	CreateRequestID   *string           `json:"create_request_id,omitempty"`
	CreateFingerprint *string           `json:"create_fingerprint,omitempty"`
	ForkFrom          *string           `json:"fork_from,omitempty"`
	WebSearch         bool              `json:"web_search,omitempty"`
	WebFetch          bool              `json:"web_fetch,omitempty"`
}

func (a apiConfigWriter) BotEntryJSON(_ context.Context, projectID, botID string) *string {
	if a.c == nil || a.c.hosts.cfg == nil {
		return nil
	}
	cfg, err := a.c.hosts.cfg.Get()
	if err != nil {
		return nil
	}
	p := findProject(&cfg, projectID)
	if p == nil {
		return nil
	}
	for j := range p.Bots {
		b := &p.Bots[j]
		if b.ID == nil || *b.ID != botID {
			continue
		}
		args := b.Args
		if args == nil {
			args = []string{}
		}
		entry := botEntryJSON{
			ID: b.ID, Name: b.Name, Kind: b.Kind, Role: b.Role, Track: b.Track,
			RuntimeOverride: b.RuntimeOverride, ManagerUse: b.ManagerUse,
			Model: b.Model, Effort: b.Effort,
			Fast: b.Fast, Persona: b.Persona, Args: args, Autostart: b.Autostart,
			InjectHooks: b.InjectHooks, AutoApprove: b.AutoApprove, Identity: b.Identity,
			Env: b.Env, HerdrSession: b.HerdrSession, CreateRequestID: b.CreateRequestID,
			CreateFingerprint: b.CreateFingerprint, ForkFrom: b.ForkFrom,
			WebSearch: b.WebSearch, WebFetch: b.WebFetch,
		}
		s, err := serdejson.MarshalString(entry)
		if err != nil {
			return nil
		}
		return &s
	}
	return nil
}

func strPtrValue(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func (a apiConfigWriter) CreateBot(ctx context.Context, projectID string, spec apicore.NewBotCfg) (apicore.CreatedBot, error) {
	svc, err := a.service()
	if err != nil {
		return apicore.CreatedBot{}, err
	}
	var replayedID, replayedName string
	replayed := false
	err = svc.UpdateAndProject(ctx, func(cfg *config.Config) error {
		p := findProject(cfg, projectID)
		if p == nil {
			return apicore.ErrNoProject
		}
		if spec.CreateRequestID != nil {
			for j := range p.Bots {
				prev := &p.Bots[j]
				if prev.CreateRequestID == nil || *prev.CreateRequestID != *spec.CreateRequestID {
					continue
				}
				if equalStrPtr(prev.CreateFingerprint, spec.CreateFingerprint) {
					replayed = true
					replayedID = strPtrValue(prev.ID)
					replayedName = prev.Name
					return nil
				}
				return &apicore.RequestIDReused{BotID: strPtrValue(prev.ID)}
			}
		}
		if spec.PickName == nil {
			return errors.New("api/core: NewBotCfg.PickName is required")
		}
		name, err := spec.PickName(func(n string) bool {
			for j := range p.Bots {
				if p.Bots[j].Name == n {
					return true
				}
			}
			return false
		})
		if err != nil {
			return err
		}
		args := spec.Args
		if args == nil {
			args = []string{}
		}
		id := spec.ID
		p.Bots = append(p.Bots, config.BotCfg{
			ID: &id, Name: name, Kind: spec.Kind, Role: cloneStrPtr(spec.Role), Track: cloneStrPtr(spec.Track),
			RuntimeOverride: nil, ManagerUse: true,
			Model: cloneStrPtr(spec.Model), Effort: cloneStrPtr(spec.Effort),
			Fast: spec.Fast, Persona: cloneStrPtr(spec.Persona), Args: args,
			Autostart: spec.Autostart, InjectHooks: spec.InjectHooks,
			AutoApprove: spec.AutoApprove, Identity: cloneStrPtr(spec.Identity),
			Env: spec.Env, HerdrSession: cloneStrPtr(spec.HerdrSession),
			CreateRequestID:   cloneStrPtr(spec.CreateRequestID),
			CreateFingerprint: cloneStrPtr(spec.CreateFingerprint), ForkFrom: cloneStrPtr(spec.ForkFrom),
		})
		return nil
	})
	if err != nil {
		var invalid *configcheck.Invalid
		if errors.As(err, &invalid) && strings.Contains(invalid.Msg, "references unknown identity") {
			return apicore.CreatedBot{}, apicore.ErrUnknownIdentity
		}
		return apicore.CreatedBot{}, convertConfigErr(err)
	}
	if replayed {
		return apicore.CreatedBot{Replayed: true, BotID: replayedID, Name: replayedName}, nil
	}
	return apicore.CreatedBot{BotID: spec.ID}, nil
}

func equalStrPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (a apiConfigWriter) PatchBot(ctx context.Context, botID string, patch apicore.BotPatch) error {
	svc, err := a.service()
	if err != nil {
		return err
	}
	return convertConfigErr(svc.UpdateAndProject(ctx, func(cfg *config.Config) error {
		var bot *config.BotCfg
		for i := range cfg.Projects {
			for j := range cfg.Projects[i].Bots {
				if id := cfg.Projects[i].Bots[j].ID; id != nil && *id == botID {
					bot = &cfg.Projects[i].Bots[j]
					break
				}
			}
			if bot != nil {
				break
			}
		}
		if bot == nil {
			return apicore.ErrNoBot
		}
		if patch.Role != nil {
			bot.Role = cloneStrPtr(*patch.Role)
		}
		if patch.Identity != nil {
			bot.Identity = filteredStrPtr(*patch.Identity)
		}
		if patch.Env != nil {
			bot.Env = maps.Clone(*patch.Env)
		}
		if patch.Model != nil {
			bot.Model = cloneStrPtr(*patch.Model)
		}
		if patch.Effort != nil {
			bot.Effort = cloneStrPtr(*patch.Effort)
		}
		if patch.Fast != nil {
			bot.Fast = *patch.Fast
		}
		if patch.Persona != nil {
			bot.Persona = filteredStrPtr(*patch.Persona)
		}
		if patch.Args != nil {
			if patch.KeepChrome && !claudechrome.Unchanged(bot.Args, *patch.Args) {
				return apicore.ErrChromeUserOnly
			}
			bot.Args = slices.Clone(*patch.Args)
		}
		if patch.ClaudeChrome != nil {
			bot.Args = claudechrome.Set(bot.Args, *patch.ClaudeChrome)
		}
		if patch.Autostart != nil {
			bot.Autostart = *patch.Autostart
		}
		if patch.Name != nil {
			bot.Name = *patch.Name
		}
		if patch.InjectHooks != nil {
			bot.InjectHooks = *patch.InjectHooks
		}
		if patch.AutoApprove != nil {
			bot.AutoApprove = *patch.AutoApprove
		}
		if patch.ManagerUse != nil {
			bot.ManagerUse = *patch.ManagerUse
		}
		if patch.Track != nil {
			bot.Track = trimmedStrPtr(*patch.Track)
		}
		if patch.RuntimeOverride != nil {
			if *patch.RuntimeOverride == nil {
				bot.RuntimeOverride = nil
			} else {
				m := runtimeSettingsMap(**patch.RuntimeOverride)
				bot.RuntimeOverride = &m
			}
		}
		return nil
	}))
}

func (a apiConfigWriter) AddBotEntry(ctx context.Context, projectID string, b config.BotCfg) error {
	svc, err := a.service()
	if err != nil {
		return err
	}
	return convertConfigErr(svc.AddBotEntry(ctx, projectID, b))
}

func (a apiConfigWriter) RemoveBotEntry(ctx context.Context, projectID, botID string) error {
	svc, err := a.service()
	if err != nil {
		return err
	}
	return convertConfigErr(svc.RemoveBotEntry(ctx, projectID, botID))
}

func (a apiConfigWriter) AddBotEntryTracked(ctx context.Context, projectID string, b config.BotCfg) ([]byte, error) {
	svc, err := a.service()
	if err != nil {
		return nil, err
	}
	written, err := svc.AddBotEntryTracked(ctx, projectID, b)
	return written, convertConfigErr(err)
}

func (a apiConfigWriter) RemoveBotEntryIfUnchanged(ctx context.Context, projectID, botID string, written []byte) error {
	svc, err := a.service()
	if err != nil {
		return err
	}
	return convertConfigErr(svc.RemoveBotEntryIfUnchanged(ctx, projectID, botID, written))
}

func (a apiConfigWriter) SetBotForkFrom(ctx context.Context, projectID, botID string, forkFrom *string) error {
	svc, err := a.service()
	if err != nil {
		return err
	}
	err = svc.SetBotForkFrom(ctx, projectID, botID, forkFrom)
	if errors.Is(err, projection.ErrNoProject) {
		return apicore.ErrNoProject
	}
	return convertConfigErr(err)
}
