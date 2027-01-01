package stateview

import (
	"context"
	"database/sql"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
)

const shareLinkSQL = "SELECT 1 FROM bot_shares WHERE bot_id = ?"

func (b Builder) BotChangedPayload(ctx context.Context, botID string) (map[string]any, bool) {
	src := b.Sources
	if b.Store == nil || src == nil || botID == "" {
		return nil, false
	}
	var bot *db.Bot
	var p *db.Project
	var run *db.Run
	var projBots []db.Bot
	var parent *parentRunState
	projRuns := map[string]db.Run{}
	var recorded string
	var last *cacheclock.LastTurn
	lastUnreadable := false
	hasRev := false
	shareBot := false
	shareEnabled := false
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
		if bot.ManagedBy == "child" && bot.ParentBotID != nil && run != nil && run.Adopted != 0 {
			pb, err := db.Fetch[db.Bot](ctx, q, *bot.ParentBotID)
			if err != nil {
				return err
			}
			if pb != nil && pb.DeletedAt == nil {
				pp, err := db.ProjectByID(ctx, q, pb.ProjectID)
				if err != nil {
					return err
				}
				if pp != nil && pp.DeletedAt == nil {
					pr, err := db.ActiveRun(ctx, q, pb.ID)
					if err != nil {
						return err
					}
					parent = &parentRunState{host: pp.Host, run: pr}
				}
			}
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
		if runtimepolicy.MayKeepWarmRounds(p.Mode, bot) {
			if last, err = cacheclock.LastTurnForBot(ctx, q, bot.ID); err != nil {
				slog.Warn("cannot read the last turn for keep-warm rounds", "bot_id", bot.ID, "error", err)
				lastUnreadable = true
			}
		}
		if p.Mode == "expert" {
			if projBots, err = db.LiveBotsOfProject(ctx, q, p.ID); err != nil {
				return err
			}
			runs, err := db.ActiveRunsOfProject(ctx, q, p.ID)
			if err != nil {
				return err
			}
			for _, r := range runs {
				if _, seen := projRuns[r.BotID]; !seen {
					projRuns[r.BotID] = r
				}
			}
		}
		if rows, linkErr := q.QueryContext(ctx, shareLinkSQL, bot.ID); linkErr == nil {
			shareEnabled = rows.Next()
			_ = rows.Close()
		}
		return nil
	})
	if err != nil || bot == nil || bot.DeletedAt != nil || p == nil || p.DeletedAt != nil {
		return nil, false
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
		shareEnabled: shareEnabled, hostStale: hostStale, cluster: cluster, parent: parent,
	})
	var runV any
	roundsMode := p.Mode
	if runtimepolicy.MayKeepWarmRounds(p.Mode, bot) {
		if runV, err = src.RunValue(ctx, *bot, run, last); err != nil || lastUnreadable {
			roundsMode = "expert"
		}
	}
	for k, v := range b.keepWarmRounds(ctx, roundsMode, *bot, runV, last) {
		patch[k] = v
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
