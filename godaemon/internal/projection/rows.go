package projection

import (
	"context"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	sqlRecentlyRemovedBots = "SELECT COUNT(*) FROM bots WHERE managed_by = 'user' AND deleted_at IS NOT NULL AND deleted_at >= ?"
	sqlUpsertProject       = `INSERT INTO projects (id, path, label, host, position, handed_off_to, mode, role_policy_json, deputy_bot_id, deputy_after_sec, specialist_dispatch, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
             ON CONFLICT(id) DO UPDATE SET path=excluded.path, label=excluded.label,
               host=excluded.host, position=excluded.position, handed_off_to=excluded.handed_off_to, mode=excluded.mode,
               role_policy_json=excluded.role_policy_json,
               deputy_bot_id=excluded.deputy_bot_id, deputy_after_sec=excluded.deputy_after_sec, specialist_dispatch=excluded.specialist_dispatch, deleted_at=NULL`
	sqlUpsertBot = `INSERT INTO bots (id, project_id, name, kind, model, role, effort, fast, persona, args_json, autostart, inject_hooks, auto_approve, identity, env_json, herdr_session, position, manager_use, track, runtime_override_json, hook_token, created_at)
                 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
                 ON CONFLICT(id) DO UPDATE SET project_id=excluded.project_id, name=excluded.name, kind=excluded.kind,
                   model=excluded.model, role=excluded.role, effort=excluded.effort, fast=excluded.fast, persona=excluded.persona, args_json=excluded.args_json, autostart=excluded.autostart, inject_hooks=excluded.inject_hooks,
                   auto_approve=excluded.auto_approve, identity=excluded.identity, env_json=excluded.env_json, herdr_session=excluded.herdr_session, position=excluded.position, manager_use=excluded.manager_use,
                   track=excluded.track, runtime_override_json=excluded.runtime_override_json, deleted_at=NULL`
	sqlEnsureConversation = "INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,?) ON CONFLICT(bot_id) DO NOTHING"
	sqlRetireBot          = "UPDATE bots SET deleted_at=? WHERE id=?"
	sqlRetireProject      = "UPDATE projects SET deleted_at=?, path=? WHERE id=?"
	sqlVacateLocation     = "UPDATE projects SET path=? WHERE id=? AND deleted_at IS NULL AND (host<>? OR path<>?)"
	sqlVacateBotName      = "UPDATE bots SET name=? WHERE id=? AND deleted_at IS NULL AND name<>?"
)

func (s *Service) projectRows(ctx context.Context, cfg config.Config, allow *Deleting, allowBulk bool, pending string) error {
	now := db.Now()
	liveProjects, liveBots := liveIDs(cfg)
	if err := s.guardRemovals(ctx, liveProjects, liveBots, allow, allowBulk); err != nil {
		s.alertOnRefusal(ctx, err)
		return err
	}
	rows, err := s.liveRows(ctx)
	if err != nil {
		return err
	}
	var removedBots []db.Bot
	for _, b := range rows.bots {
		if !liveBots[b.ID] {
			removedBots = append(removedBots, b)
		}
	}
	var removedProjects []db.Project
	for _, p := range rows.projects {
		if !liveProjects[p.ID] {
			removedProjects = append(removedProjects, p)
		}
	}
	return s.Store.Write(ctx, func(q db.CoreConn) error {
		if err := s.vacateLocations(ctx, q, cfg, removedProjects); err != nil {
			return err
		}
		if err := s.vacateBotNames(ctx, q, cfg); err != nil {
			return err
		}
		for at, p := range cfg.Projects {
			pid := *p.ID
			for _, b := range removedBots {
				if b.ProjectID == pid {
					if err := s.retireBot(ctx, q, b, now); err != nil {
						return err
					}
				}
			}
			if err := upsertProject(ctx, q, p, at, now); err != nil {
				return err
			}
			for botAt, b := range p.Bots {
				b.ManagerUse = b.ManagerUse && !onVoiceLogin(cfg, p, b)
				if err := s.upsertBot(ctx, q, pid, b, botAt, now); err != nil {
					return err
				}
			}
		}
		for _, b := range removedBots {
			if !liveProjects[b.ProjectID] {
				if err := s.retireBot(ctx, q, b, now); err != nil {
					return err
				}
			}
		}
		for _, p := range removedProjects {
			if _, err := q.ExecContext(ctx, sqlRetireProject, now, p.Path, p.ID); err != nil {
				return err
			}
		}
		return completePendingWrite(ctx, q, pending)
	})
}

func upsertProject(ctx context.Context, q db.CoreConn, p config.ProjectCfg, at int, now string) error {
	policy := p.RolePolicy
	if policy == nil {
		policy = map[string]any{}
	}
	policyJSON, err := serdejson.MarshalString(policy)
	if err != nil {
		return err
	}
	var handedOffTo, deputyBot any
	var deputyAfter any
	if p.HandedOffTo != nil {
		handedOffTo = strings.TrimSpace(*p.HandedOffTo)
	}
	if p.Deputy != nil {
		deputyBot, deputyAfter = p.Deputy.BotID, int64(p.Deputy.AfterSec)
	}
	_, err = q.ExecContext(ctx, sqlUpsertProject, *p.ID, p.Path, p.Label, p.HostOrDefault(), int64(at), handedOffTo, p.ModeOrDefault(), policyJSON, deputyBot, deputyAfter, p.SpecialistDispatch, now)
	return err
}

func onVoiceLogin(cfg config.Config, p config.ProjectCfg, b config.BotCfg) bool {
	return b.Identity != nil && slices.ContainsFunc(cfg.Identities, func(id config.IdentityCfg) bool {
		return id.Name == *b.Identity && (id.IsHostless() || id.HostOrLocal() == p.HostOrDefault()) && voicecall.UsesCallAudio(id.Env)
	})
}

func (s *Service) upsertBot(ctx context.Context, q db.CoreConn, projectID string, b config.BotCfg, at int, now string) error {
	args := b.Args
	if args == nil {
		args = []string{}
	}
	argsJSON, err := serdejson.MarshalString(args)
	if err != nil {
		return err
	}
	env := b.Env
	if env == nil {
		env = map[string]string{}
	}
	envJSON, err := serdejson.MarshalString(env)
	if err != nil {
		return err
	}
	var override any
	if b.RuntimeOverride != nil {
		text, err := serdejson.MarshalString(*b.RuntimeOverride)
		if err != nil {
			return err
		}
		override = text
	}
	var model, effort, persona, track any
	if b.Model != nil && strings.TrimSpace(*b.Model) != "" {
		model = runaux.CanonicalModel(b.Kind, strings.TrimSpace(*b.Model))
	}
	if b.Effort != nil {
		if e, err := config.NormalizeEffort(b.Kind, *b.Effort); err == nil && e != "" {
			effort = e
		}
	}
	if b.Persona != nil && strings.TrimSpace(*b.Persona) != "" {
		persona = *b.Persona
	}
	if b.Track != nil && strings.TrimSpace(*b.Track) != "" {
		track = strings.TrimSpace(*b.Track)
	}
	id := *b.ID
	if _, err := q.ExecContext(ctx, sqlUpsertBot, id, projectID, b.Name, b.Kind, model, b.Role, effort, flag(b.Fast), persona, argsJSON, flag(b.Autostart), flag(b.InjectHooks), flag(b.AutoApprove),
		b.Identity, envJSON, b.HerdrSession, int64(at), flag(b.ManagerUse), track, override, s.newToken(), now); err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, sqlEnsureConversation, s.newID(), id, now)
	return err
}

func flag(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *Service) retireBot(ctx context.Context, q db.CoreConn, b db.Bot, now string) error {
	if _, err := q.ExecContext(ctx, sqlRetireBot, now, b.ID); err != nil {
		return err
	}
	s.logger().Info("bot removed from config.toml; soft-deleted", "bot", b.Name, "bot_id", b.ID, "http", configcheck.HTTPCaller(ctx))
	return nil
}

func (s *Service) vacateLocations(ctx context.Context, q db.CoreConn, cfg config.Config, removed []db.Project) error {
	for _, p := range cfg.Projects {
		if _, err := q.ExecContext(ctx, sqlVacateLocation, "vacated:"+s.newID(), p.ID, p.HostOrDefault(), p.Path); err != nil {
			return err
		}
	}
	for _, p := range removed {
		if _, err := q.ExecContext(ctx, sqlVacateLocation, "vacated:"+s.newID(), p.ID, "", ""); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) vacateBotNames(ctx context.Context, q db.CoreConn, cfg config.Config) error {
	for _, p := range cfg.Projects {
		for _, b := range p.Bots {
			if b.ID == nil {
				continue
			}
			if _, err := q.ExecContext(ctx, sqlVacateBotName, "vacated:"+s.newID(), *b.ID, b.Name); err != nil {
				return err
			}
		}
	}
	return nil
}
