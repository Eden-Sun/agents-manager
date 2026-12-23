package stateview

import (
	"context"
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

func (b Builder) BotChangedPayload(ctx context.Context, botID string) (map[string]any, bool) {
	src := b.Sources
	if b.Store == nil || src == nil || botID == "" {
		return nil, false
	}
	var bot *db.Bot
	var p *db.Project
	var run *db.Run
	var projBots []db.Bot
	projRuns := map[string]db.Run{}
	var recorded string
	hasRev := false
	shareBot := false
	err := b.Store.Read(func(q db.CoreConn) error {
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
		if shareBot, err = db.IsShareBot(ctx, q, bot.ID); err != nil {
			return err
		}
		if run != nil {
			rows, scanErr := q.QueryContext(ctx, "SELECT policy_rev FROM runs WHERE id = ? AND policy_rev IS NOT NULL", run.ID)
			if scanErr == nil {
				if rows.Next() {
					var rev sql.NullString
					if err := rows.Scan(db.StrictDests(&rev)...); err == nil && rev.Valid {
						recorded = rev.String
						hasRev = true
					}
				} else if err := rows.Err(); err != nil {
					_ = rows.Close()
					return err
				}
				_ = rows.Close()
			}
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

	sharing, err := core.SharedIDs(ctx, b.Store)
	if err != nil {
		sharing = map[string]bool{}
	}
	rolePolicy := RolePolicy(*p)
	policyDrift := false
	if hasRev {
		if now, known := src.PolicyRevNow(*bot, rolePolicy, shareBot); known {
			policyDrift = now != recorded
		}
	}
	var shimStale bool
	if p.Host == localHost {
		shimStale = src.LocalShimStale(bot.ID, run != nil)
	} else {
		shimStale = src.StaleHosts()[p.Host]
	}
	var runtimePolicy *string
	if run != nil {
		runtimePolicy = run.RuntimeRolePolicy
	}
	runDrift := run != nil && RolePolicyDrifted(runtimePolicy, p.ID, p.Host, p.Mode, bot.Role)
	urlPending := p.Host != localHost && run != nil && run.DaemonURLInjected == 0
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
	deferred := src.Deferred(bot.ID)
	var cluster any
	projectClusters := map[string]any{}
	if p.Mode == "expert" {
		clusters := src.ClusterNames(p.ID, projBots, projRuns)
		for id, c := range clusters {
			projectClusters[id] = c
		}
		if c, ok := clusters[bot.ID]; ok {
			cluster = c
		}
	}
	effectiveModel, turboState := src.Turbo(ctx, *bot, run)
	patch := map[string]any{
		"effective_model":     effectiveModel,
		"turbo":               turboState,
		"name":                name,
		"role":                optStr(bot.Role),
		"track":               optStr(bot.Track),
		"manager_use":         bot.ManagerUse == 1,
		"primary":             bot.IsPrimary == 1,
		"primary_position":    bot.PrimaryPosition,
		"model":               optStr(bot.Model),
		"effort":              optStr(bot.Effort),
		"fast":                bot.Fast == 1,
		"identity":            optStr(bot.Identity),
		"persona":             optStr(bot.Persona),
		"args":                botArgs(*bot),
		"autostart":           bot.Autostart == 1,
		"inject_hooks":        bot.InjectHooks == 1,
		"auto_approve":        bot.AutoApprove == 1,
		"env":                 botEnv(*bot),
		"managed_by":          bot.ManagedBy,
		"parent_bot_id":       optStr(bot.ParentBotID),
		"runtime_override":    override,
		"runtime_role_policy": optStr(runtimePolicy),
		"daemon_url_pending":  urlPending,
		"role_pending":        shimStale || policyDrift || urlPending || runDrift,
		"policy_pending":      policyDrift || runDrift,
		"needs_restart":       run != nil && src.LaunchStale(*bot, *run) && !deferred,
		"live_apply_deferred": deferred,
		"cluster":             cluster,
		"share_enabled":       sharing[bot.ID],
	}
	if cfg, cfgErr := src.Config(ctx); cfgErr == nil && cfg.AutoLowPriority != nil {
		patch["auto_low_priority"] = cfg.AutoLowPriority(bot.ID, bot.Role)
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
			deputy = map[string]any{"bot_id": *p.DeputyBotID, "after_sec": optInt(p.DeputyAfterSec)}
		}
		out["project_deputy"] = deputy
	}
	return out, true
}
