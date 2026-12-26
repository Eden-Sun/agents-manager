package panes

import (
	"context"
	"database/sql"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	sqlRunHost    = "SELECT host FROM runs WHERE id=?"
	sqlOwnsChild  = "SELECT EXISTS(SELECT 1 FROM bots b JOIN runs r ON r.bot_id=b.id JOIN projects p ON p.id=b.project_id WHERE b.deleted_at IS NULL AND b.managed_by='child' AND b.parent_bot_id=? AND r.state IN ('starting','running','stopping') AND r.pane_id=? AND COALESCE(r.host,p.host)=? AND COALESCE(r.herdr_session,?)=?)"
	sqlRegistered = "SELECT EXISTS(SELECT 1 FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id WHERE r.state IN ('starting','running','stopping') AND COALESCE(r.host,p.host)=? AND COALESCE(r.herdr_session,?)=? AND r.pane_id=?)"
	sqlPaneBots   = "SELECT DISTINCT r.bot_id FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id WHERE r.state IN ('starting','running','stopping') AND COALESCE(r.host,p.host)=? AND COALESCE(r.herdr_session,?)=? AND r.pane_id=?"

	kindContext = "context"
	kindPane    = "pane"
	kindAgent   = "agent"

	msgSessionUnavailable = "herdr session unavailable"
	msgAgentPaneForbidden = "請改用 herdr agent prompt"
	msgPhonePaneForbidden = "語音通話期間 bot 不能操作這個 pane"
)

type Request struct {
	Kind    string
	Target  *string
	Session *string
	Machine *string
}

type Caller struct {
	BotID            string
	IsChildPrincipal bool
}

type Fences interface {
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
}

type Sessions interface {
	SessionForBot(bot db.Bot, host string) (string, bool)
	SessionRoutable(host, session string) bool
}

type Herdr interface {
	PaneGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (*ports.HerdrPaneInfo, error)
	AgentGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, target string) (*ports.HerdrAgentInfo, error)
	AgentList(ctx context.Context, fence ports.HostFence, session ports.SessionID) ([]ports.HerdrAgentInfo, error)
}

type AuthorityDeps struct {
	Store    *db.CoreStore
	Hosts    Fences
	Sessions Sessions
	Herdr    Herdr
	OnPhone  func(bot string) bool
}

type Authority struct{ deps AuthorityDeps }

func NewAuthority(d AuthorityDeps) (*Authority, error) {
	if d.Store == nil || d.Hosts == nil || d.Sessions == nil || d.Herdr == nil {
		return nil, ErrMissingDeps
	}
	return &Authority{deps: d}, nil
}

type callerState struct {
	bot     db.Bot
	host    string
	run     *db.Run
	runHost *string
}

func (a *Authority) Authorize(ctx context.Context, caller Caller, in Request) (map[string]any, error) {
	st, err := a.load(ctx, caller.BotID)
	if err != nil {
		return nil, err
	}
	if st.runHost != nil && *st.runHost != st.host {
		return nil, forbidden(map[string]any{"error": "run_host_mismatch"})
	}
	fallback, ok := a.deps.Sessions.SessionForBot(st.bot, st.host)
	if !ok {
		return nil, upstream(msgSessionUnavailable)
	}
	session := fallback
	if st.run != nil && st.run.HerdrSession != nil {
		session = *st.run.HerdrSession
	}
	if (in.Session != nil && *in.Session != session) || (in.Machine != nil && *in.Machine != st.host) {
		return nil, forbidden(map[string]any{"error": "herdr_context_mismatch"})
	}
	switch in.Kind {
	case kindContext:
		return map[string]any{"allowed": true}, nil
	case kindPane, kindAgent:
	default:
		return nil, bad("unknown pane selector kind")
	}
	if in.Target == nil || *in.Target == "" {
		return nil, bad("target required")
	}
	fence, err := a.deps.Hosts.Fence(ctx, st.host)
	if err != nil || fence == nil || !a.deps.Sessions.SessionRoutable(st.host, session) {
		return nil, upstream(msgSessionUnavailable)
	}
	paneID := *in.Target
	if in.Kind == kindAgent {
		agent, err := a.deps.Herdr.AgentGet(ctx, *fence, session, *in.Target)
		if err != nil {
			return nil, upstream(err.Error())
		}
		if agent == nil {
			return nil, notFound("agent")
		}
		paneID = agent.PaneID
	}
	pane, err := a.deps.Herdr.PaneGet(ctx, *fence, session, paneID)
	if err != nil {
		return nil, upstream(err.Error())
	}
	if pane == nil {
		return nil, notFound("pane")
	}
	agents, err := a.deps.Herdr.AgentList(ctx, *fence, session)
	if err != nil {
		return nil, upstream(err.Error())
	}
	own := st.run != nil && st.run.PaneID != nil && *st.run.PaneID == paneID
	onPhone, err := a.onPhone(ctx, st.host, fallback, session, paneID)
	if err != nil {
		return nil, upstream(err.Error())
	}
	if onPhone {
		return nil, forbidden(map[string]any{"error": "phone_mode_pane_forbidden", "message": msgPhonePaneForbidden})
	}
	child, registered, err := a.owners(ctx, caller, st, paneID, fallback, session)
	if err != nil {
		return nil, upstream(err.Error())
	}
	isAgent := (pane.Agent != nil && *pane.Agent != "") || registered ||
		slices.ContainsFunc(agents, func(g ports.HerdrAgentInfo) bool { return g.PaneID == paneID })
	if isAgent && !own && !child {
		return nil, forbidden(map[string]any{"error": "agent_pane_forbidden", "message": msgAgentPaneForbidden})
	}
	return map[string]any{"allowed": true, "pane_id": paneID}, nil
}

func (a *Authority) load(ctx context.Context, botID string) (*callerState, error) {
	var st *callerState
	var denied *ports.LcError
	err := a.deps.Store.Read(func(q db.CoreConn) error {
		bot, err := db.Fetch[db.Bot](ctx, q, botID)
		if err != nil {
			return err
		}
		if bot == nil || bot.DeletedAt != nil {
			denied = forbidden(map[string]any{"error": "bot_unavailable"})
			return nil
		}
		project, err := db.Fetch[db.Project](ctx, q, bot.ProjectID)
		if err != nil {
			return err
		}
		if project == nil || project.DeletedAt != nil || project.HandedOffTo != nil {
			denied = forbidden(map[string]any{"error": "project_unavailable"})
			return nil
		}
		run, err := db.ActiveRun(ctx, q, botID)
		if err != nil {
			return err
		}
		out := &callerState{bot: *bot, host: project.Host, run: run}
		if run != nil {
			var host sql.NullString
			if err := fetchOne(ctx, q, &host, sqlRunHost, run.ID); err != nil {
				return err
			}
			if host.Valid {
				out.runHost = &host.String
			}
		}
		st = out
		return nil
	})
	switch {
	case err != nil:
		return nil, upstream(err.Error())
	case denied != nil:
		return nil, denied
	}
	return st, nil
}

func (a *Authority) onPhone(ctx context.Context, host, fallback, session, paneID string) (bool, error) {
	if a.deps.OnPhone == nil {
		return false, nil
	}
	found := false
	err := a.deps.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlPaneBots, host, fallback, session, paneID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var bot string
			if err := rows.Scan(&bot); err != nil {
				return err
			}
			found = found || a.deps.OnPhone(bot)
		}
		return rows.Err()
	})
	return found, err
}

func (a *Authority) owners(ctx context.Context, caller Caller, st *callerState, paneID, fallback, session string) (child, registered bool, err error) {
	err = a.deps.Store.Read(func(q db.CoreConn) error {
		if !caller.IsChildPrincipal && st.bot.ManagedBy != "child" {
			if err := fetchOne(ctx, q, &child, sqlOwnsChild, st.bot.ID, paneID, st.host, fallback, session); err != nil {
				return err
			}
		}
		return fetchOne(ctx, q, &registered, sqlRegistered, st.host, fallback, session, paneID)
	})
	return child, registered, err
}

func fetchOne(ctx context.Context, q db.CoreConn, dst any, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	if err := rows.Scan(db.StrictDests(dst)...); err != nil {
		return err
	}
	return rows.Close()
}

func bad(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBad, Message: message}
}

func notFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func upstream(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: message}
}
