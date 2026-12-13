package core

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type botChangedSnapshotter interface {
	BotChangedPayload(ctx context.Context, botID string) (map[string]any, bool)
}

func optStringAny(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func optIntAny(n *int64) any {
	if n == nil {
		return nil
	}
	return *n
}

func jsonStringList(raw string) []any {
	if v, err := serdejson.DecodeAny(raw); err == nil {
		if list, ok := v.([]any); ok {
			for _, x := range list {
				if _, isStr := x.(string); !isStr {
					return []any{}
				}
			}
			return list
		}
	}
	return []any{}
}

func jsonStringMap(raw string) map[string]any {
	if v, err := serdejson.DecodeAny(raw); err == nil {
		if m, ok := v.(map[string]any); ok {
			for _, x := range m {
				if _, isStr := x.(string); !isStr {
					return map[string]any{}
				}
			}
			return m
		}
	}
	return map[string]any{}
}

func rolePolicyDrifted(runtimePolicy *string, projectID, host, mode string, role *string) bool {
	r := ""
	if role != nil {
		r = *role
	}
	if runtimePolicy != nil {
		return *runtimePolicy != fmt.Sprintf("%s:%s:%s:%s", projectID, host, mode, r)
	}
	return !(mode == "parent_child" && r == "")
}

func fallbackBotChangedPayload(ctx context.Context, rt *Runtime, botID string) (map[string]any, bool) {
	if rt == nil || rt.Store == nil || botID == "" {
		return nil, false
	}
	var bot *db.Bot
	var p *db.Project
	var run *db.Run
	var projBots []db.Bot
	projRuns := map[string]db.Run{}
	err := rt.Store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, botID)
		if err != nil || bot == nil || bot.DeletedAt != nil {
			return err
		}
		p, err = db.ProjectByID(ctx, q, bot.ProjectID)
		if err != nil || p == nil || p.DeletedAt != nil {
			return err
		}
		run, err = db.ActiveRun(ctx, q, bot.ID)
		if err != nil {
			return err
		}
		if p.Mode == "expert" {
			allBots, err := db.LiveBots(ctx, q)
			if err != nil {
				return err
			}
			for _, x := range allBots {
				if x.ProjectID == p.ID {
					projBots = append(projBots, x)
				}
			}
			allRuns, err := db.AllActiveRuns(ctx, q)
			if err != nil {
				return err
			}
			botSet := make(map[string]struct{}, len(projBots))
			for _, x := range projBots {
				botSet[x.ID] = struct{}{}
			}
			for _, r := range allRuns {
				if _, ok := botSet[r.BotID]; ok {
					if _, seen := projRuns[r.BotID]; !seen {
						projRuns[r.BotID] = r
					}
				}
			}
		}
		return nil
	})
	if err != nil || bot == nil || bot.DeletedAt != nil || p == nil || p.DeletedAt != nil {
		return nil, false
	}
	var runtimePolicy *string
	if run != nil {
		runtimePolicy = run.RuntimeRolePolicy
	}
	runDrift := run != nil && rolePolicyDrifted(runtimePolicy, p.ID, p.Host, p.Mode, bot.Role)
	urlPending := p.Host != "local" && run != nil && run.DaemonURLInjected == 0
	name := bot.Name
	if bot.ManagedBy == "child" {
		name = reconcile.ShortChildName(p.Label, bot.Name)
	}
	var override any
	if bot.RuntimeOverrideJSON != nil {
		if v, decErr := serdejson.DecodeAny(*bot.RuntimeOverrideJSON); decErr == nil {
			override = v
		}
	}
	needsRestart := false
	if run != nil && rt.Patching != nil {
		needsRestart = rt.Patching.LaunchRevStale(*bot, *run)
	}
	var cluster any
	projectClusters := map[string]any{}
	if p.Mode == "expert" {
		clusters := expertcluster.NamesByBot(expertcluster.ClustersOf(projBots, projRuns, p.ID))
		for id, c := range clusters {
			projectClusters[id] = c
		}
		if c, ok := clusters[bot.ID]; ok {
			cluster = c
		}
	}
	patch := map[string]any{
		"name":                name,
		"role":                optStringAny(bot.Role),
		"track":               optStringAny(bot.Track),
		"manager_use":         bot.ManagerUse == 1,
		"primary":             bot.IsPrimary == 1,
		"primary_position":    bot.PrimaryPosition,
		"model":               optStringAny(bot.Model),
		"effort":              optStringAny(bot.Effort),
		"fast":                bot.Fast == 1,
		"identity":            optStringAny(bot.Identity),
		"persona":             optStringAny(bot.Persona),
		"args":                jsonStringList(bot.ArgsJSON),
		"autostart":           bot.Autostart == 1,
		"inject_hooks":        bot.InjectHooks == 1,
		"auto_approve":        bot.AutoApprove == 1,
		"env":                 jsonStringMap(bot.EnvJSON),
		"managed_by":          bot.ManagedBy,
		"parent_bot_id":       optStringAny(bot.ParentBotID),
		"runtime_override":    override,
		"runtime_role_policy": optStringAny(runtimePolicy),
		"daemon_url_pending":  urlPending,
		"role_pending":        urlPending || runDrift,
		"policy_pending":      runDrift,
		"needs_restart":       needsRestart,
		"cluster":             cluster,
	}
	out := map[string]any{
		"bot_id":           bot.ID,
		"project_id":       p.ID,
		"patch":            patch,
		"project_clusters": projectClusters,
	}
	if p.Mode == "expert" {
		var deputy any
		if p.DeputyBotID != nil {
			deputy = map[string]any{"bot_id": *p.DeputyBotID, "after_sec": optIntAny(p.DeputyAfterSec)}
		}
		out["project_deputy"] = deputy
	}
	return out, true
}

func buildBotChangedPayload(ctx context.Context, rt *Runtime, id string) map[string]any {
	if rt != nil && rt.Views != nil {
		if s, ok := rt.Views.(botChangedSnapshotter); ok {
			if payload, ok := s.BotChangedPayload(ctx, id); ok {
				return payload
			}
		}
	}
	if payload, ok := fallbackBotChangedPayload(ctx, rt, id); ok {
		return payload
	}
	return map[string]any{"bot_id": id}
}

func emitBotChanged(ctx context.Context, rt *Runtime, id string) {
	if rt == nil || rt.Emit == nil {
		return
	}
	rt.Emit("bot_changed", buildBotChangedPayload(ctx, rt, id))
}
