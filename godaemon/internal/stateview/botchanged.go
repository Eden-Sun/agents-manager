package stateview

import (
	"context"
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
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
	hostStale := false
	if p.Host != localHost {
		hostStale = src.StaleHosts()[p.Host]
	}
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
	patch := b.sharedBotFields(ctx, *p, *bot, run, botFacts{
		rolePolicy: RolePolicy(*p), recordedRev: recorded, hasRev: hasRev, shareBot: shareBot,
		shareEnabled: sharing[bot.ID], hostStale: hostStale, cluster: cluster,
	})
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
