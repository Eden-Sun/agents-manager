package herdrrecovery

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
)

const sqlSupervisorBot = "SELECT bot_id FROM supervisors LIMIT 1"

type Resumable struct {
	BotID string
	Name  string
}

type LostChild struct {
	BotID       string
	Name        string
	ParentBotID *string
	Title       *string
}

type Affected struct {
	Resume   []Resumable
	Children []LostChild
	Busy     []string
}

func InDefaultSession(run db.Run) bool {
	return run.HerdrSession != nil && *run.HerdrSession == "default"
}

func AffectedOn(ctx context.Context, q db.CoreConn, host string) (Affected, error) {
	var out Affected
	runs, err := db.AllActiveRuns(ctx, q)
	if err != nil {
		return Affected{}, err
	}
	var resume []reconcile.Target
	for _, run := range runs {
		bot, err := db.Fetch[db.Bot](ctx, q, run.BotID)
		if err != nil {
			return Affected{}, err
		}
		if bot == nil || bot.DeletedAt != nil {
			continue
		}
		botHost, err := db.BotHost(ctx, q, bot.ID)
		if err != nil {
			return Affected{}, err
		}
		if botHost != host {
			continue
		}
		if InDefaultSession(run) || (bot.HerdrSession != nil && *bot.HerdrSession == "default") {
			continue
		}
		parent := bot.ParentBotID
		if parent != nil && *parent == "" {
			parent = nil
		}
		if bot.ManagedBy == "child" || parent != nil {
			name := bot.Name
			if bot.ManagedBy == "child" {
				project, err := db.ProjectByID(ctx, q, bot.ProjectID)
				if err != nil {
					return Affected{}, err
				}
				label := ""
				if project != nil {
					label = project.Label
				}
				name = reconcile.ShortChildName(label, bot.Name)
			}
			out.Children = append(out.Children, LostChild{BotID: bot.ID, Name: name, ParentBotID: parent, Title: run.AgentTitle})
			continue
		}
		why := ""
		switch run.AgentStatus {
		case "working", "blocked":
			why = run.AgentStatus
		default:
			turn, err := db.InFlightTurn(ctx, q, run.ID)
			if err != nil {
				return Affected{}, err
			}
			if turn != nil {
				why = "turn_in_flight"
			}
		}
		if why != "" {
			out.Busy = append(out.Busy, fmt.Sprintf("%s (%s)", bot.Name, why))
		}
		resume = append(resume, reconcile.Target{BotID: bot.ID, Name: bot.Name})
	}
	supervisor, err := supervisorBot(ctx, q)
	if err != nil {
		return Affected{}, err
	}
	for _, t := range reconcile.SupervisorLast(resume, supervisor) {
		out.Resume = append(out.Resume, Resumable{BotID: t.BotID, Name: t.Name})
	}
	return out, nil
}

func supervisorBot(ctx context.Context, q db.CoreConn) (*string, error) {
	rows, err := q.QueryContext(ctx, sqlSupervisorBot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var id sql.NullString
	if err := rows.Scan(db.StrictDests(&id)...); err != nil {
		return nil, err
	}
	if !id.Valid || id.String == "" {
		return nil, rows.Err()
	}
	return &id.String, rows.Err()
}
