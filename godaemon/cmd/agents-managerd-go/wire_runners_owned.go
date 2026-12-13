package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/spawnhints"
)

const (
	sqlOwnedRuns = `SELECT r.workspace_id, r.tab_id, r.pane_id FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id
          WHERE p.host = ? AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND b.deleted_at IS NULL
            AND r.state IN ('starting','running','stopping')`
	sqlOwnedHints = `SELECT NULL, NULL, h.pane_id FROM spawn_hints h
         JOIN bots b ON b.id = h.bot_id JOIN projects p ON p.id = b.project_id
         WHERE h.host = ? AND p.host = ? AND p.deleted_at IS NULL AND p.handed_off_to IS NULL
           AND b.deleted_at IS NULL AND h.created_at >= ?`
	sqlOwnedPreviews = `SELECT NULL, NULL, v.pane_id FROM bot_previews v
         JOIN bots b ON b.id = v.bot_id JOIN projects p ON p.id = b.project_id
         WHERE v.host = ? AND p.host = ? AND p.deleted_at IS NULL AND p.handed_off_to IS NULL
           AND b.deleted_at IS NULL AND v.pane_id IS NOT NULL`
	sqlHandedOffRuns = `SELECT NULLIF(r.workspace_id,''), NULLIF(r.tab_id,''), NULLIF(r.pane_id,'')
               FROM runs r JOIN bots b ON b.id = r.bot_id WHERE b.project_id = ? AND b.deleted_at IS NULL AND COALESCE(r.herdr_session, b.herdr_session, ?) = ?
                AND r.state IN ('starting','running','stopping')`
	sqlOpenRestart = `SELECT payload_json FROM intents
         WHERE kind='restart' AND subject_id=? AND host=? AND status IN ('pending','running')`
)

var (
	errStopUnreadable   = errors.New("run_state_unreadable")
	errStopStillActive  = errors.New("run_still_active")
	errStopNotConfirmed = errors.New("stop_not_confirmed")
)

type sharedOwned struct{ *hosts.Owned }

var _ reconcile.SharedOwned = (*sharedOwned)(nil)

func (o *sharedOwned) CoversAgent(a ports.HerdrAgentInfo) bool {
	return o.Owned.CoversAgent(a.WorkspaceID, a.TabID, a.PaneID)
}

func (o *sharedOwned) CoversPane(p map[string]any) bool {
	field := func(key string) string { s, _ := p[key].(string); return s }
	return o.Owned.CoversPane(field("workspace_id"), field("tab_id"), field("pane_id"))
}

func (o *sharedOwned) collect(ctx context.Context, q db.CoreConn, stmt string, args ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ws, tab, pane sql.NullString
		if err := rows.Scan(db.StrictDests(&ws, &tab, &pane)...); err != nil {
			return err
		}
		if ws.Valid {
			o.Workspaces[ws.String] = true
		}
		if tab.Valid {
			o.Tabs[tab.String] = true
		}
		if pane.Valid {
			o.Panes[pane.String] = true
		}
	}
	return rows.Err()
}

func loadSharedOwned(ctx context.Context, store *db.CoreStore, host string) (*sharedOwned, error) {
	o := &sharedOwned{hosts.NewOwned()}
	err := store.Read(func(q db.CoreConn) error {
		projects, err := db.LiveProjects(ctx, q)
		if err != nil {
			return err
		}
		for _, p := range projects {
			if p.Host == host && p.HandedOffTo == nil && p.WorkspaceID != nil {
				o.Workspaces[*p.WorkspaceID] = true
			}
		}
		if err := o.collect(ctx, q, sqlOwnedRuns, host); err != nil {
			return err
		}
		if err := o.collect(ctx, q, sqlOwnedHints, host, host, db.IsoIn(-int64(spawnhints.MaxAge.Seconds()))); err != nil {
			return err
		}
		return o.collect(ctx, q, sqlOwnedPreviews, host, host)
	})
	if err != nil {
		return nil, err
	}
	return o, nil
}

func loadHandoffFootprint(ctx context.Context, store *db.CoreStore, host, session, hostSession string) (*sharedOwned, error) {
	o := &sharedOwned{hosts.NewOwned()}
	err := store.Read(func(q db.CoreConn) error {
		projects, err := db.LiveProjects(ctx, q)
		if err != nil {
			return err
		}
		for _, p := range projects {
			if p.Host != host || p.HandedOffTo == nil {
				continue
			}
			if err := o.collect(ctx, q, sqlHandedOffRuns, p.ID, hostSession, session); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return o, nil
}

type supervisorOwned struct {
	roles    map[string]string
	projects map[string]bool
}

func (o supervisorOwned) Owns(b db.Bot) bool {
	if _, ok := o.roles[b.ID]; ok || o.projects[b.ProjectID] {
		return true
	}
	return o.child(b)
}

func (o supervisorOwned) child(b db.Bot) bool {
	if b.ParentBotID == nil {
		return false
	}
	_, ok := o.roles[*b.ParentBotID]
	return ok
}

func (o supervisorOwned) Role(b db.Bot) string {
	if role, ok := o.roles[b.ID]; ok {
		return role
	}
	if o.child(b) {
		return "AGM 開出去的子 agent"
	}
	return "AGM 專案裡的常駐工人"
}

func loadSupervisorOwned(ctx context.Context, store *db.CoreStore) (reconcile.RetireOwned, error) {
	o := supervisorOwned{roles: map[string]string{}, projects: map[string]bool{}}
	err := store.Read(func(q db.CoreConn) error {
		for _, stmt := range []string{
			"SELECT bot_id, project_id, 'patrol' FROM supervisors",
			"SELECT bot_id, project_id, role FROM supervisor_roles",
		} {
			if err := o.collect(ctx, q, stmt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return o, nil
}

func (o supervisorOwned) collect(ctx context.Context, q db.CoreConn, stmt string) error {
	rows, err := q.QueryContext(ctx, stmt)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var bot, project sql.NullString
		var role string
		if err := rows.Scan(db.StrictDests(&bot, &project, &role)...); err != nil {
			return err
		}
		if bot.String != "" {
			if _, seen := o.roles[bot.String]; !seen {
				label := "AGM 總管（巡檢）"
				if role == "responder" {
					label = "AGM 協調者"
				}
				o.roles[bot.String] = label
			}
		}
		if project.String != "" {
			o.projects[project.String] = true
		}
	}
	return rows.Err()
}

func runnerScalar(ctx context.Context, store *db.CoreStore, stmt string, args ...any) (text string, found bool, err error) {
	err = store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&text)...); err != nil {
				return err
			}
			found = true
		}
		return rows.Err()
	})
	return text, found, err
}

func runnerOpenRestart(ctx context.Context, store *db.CoreStore, host, bot, run string) (bool, error) {
	raw, found, err := runnerScalar(ctx, store, sqlOpenRestart, bot, host)
	if err != nil || !found {
		return false, err
	}
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		return false, nil
	}
	payload, _ := v.(map[string]any)
	from, ok := payload["from_run_id"].(string)
	return ok && from == run, nil
}

func paneKey(host, session, pane string) events.PaneKey {
	return events.PaneKey{Host: host, Session: session, Pane: pane}
}

func runnerPanesCfg(c *core) config.PanesCfg {
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		slog.Warn("pane settings unreadable; using the defaults this round", "error", err)
		return config.DefaultPanesCfg()
	}
	return cfg.Panes
}

type runnerIdentities struct{ c *core }

func (i runnerIdentities) IdentitiesForHost(ctx context.Context, host string) []config.IdentityCfg {
	return i.c.run.probes.identities(ctx, host)
}
