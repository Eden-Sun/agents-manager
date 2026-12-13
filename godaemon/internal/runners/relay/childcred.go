package relay

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	sqlChildCredential  = "SELECT token_hash,parent_bot_id,state,expires_at,host,herdr_session,child_bot_id,run_id,pane_id FROM child_credentials WHERE spawn_id=?"
	sqlRevokePending    = "UPDATE child_credentials SET state='revoked' WHERE spawn_id=? AND state='pending'"
	sqlRevokeCredential = "UPDATE child_credentials SET state='revoked' WHERE spawn_id=?"
	sqlIssueCredential  = "INSERT INTO child_credentials(spawn_id,token_hash,parent_bot_id,child_name,host,herdr_session,pane_id,state,created_at,expires_at) VALUES(?,?,?,?,?,?,?,'pending',?,?)"
	sqlSpawnBot         = "SELECT id,project_id,name,kind,identity,managed_by,parent_bot_id,hook_token,deleted_at,model FROM bots WHERE id=?"
)

func HashChildToken(token string) string {
	s := sha256.Sum256([]byte(token))
	return hex.EncodeToString(s[:])
}

type ChildAgent struct {
	PaneID          string
	TerminalID      *string
	NativeSessionID *string
}

type HerdrAgents interface {
	AgentList(ctx context.Context, host, session string) (agents []ChildAgent, fenceCurrent bool, err error)
}

type ChildPrincipal struct {
	ChildID, ParentID string
}

type spawnBot struct {
	ID, ProjectID, Name, Kind, ManagedBy, HookToken string
	Identity, ParentBotID, DeletedAt, Model         *string
}

func (d *Deps) loadSpawnBot(ctx context.Context, id string) (*spawnBot, error) {
	return loadSpawnBot(ctx, d.read, id)
}

func loadSpawnBot(ctx context.Context, read func(func(db.CoreConn) error) error, id string) (*spawnBot, error) {
	var b spawnBot
	var ident, parent, deleted, model sql.NullString
	var found bool
	err := read(func(q db.CoreConn) error {
		var err error
		found, err = scanOne(ctx, q, sqlSpawnBot, []any{id}, &b.ID, &b.ProjectID, &b.Name, &b.Kind, &ident, &b.ManagedBy, &parent, &b.HookToken, &deleted, &model)
		return err
	})
	if err != nil || !found {
		return nil, err
	}
	b.Identity, b.ParentBotID, b.DeletedAt, b.Model = ns(ident), ns(parent), ns(deleted), ns(model)
	return &b, nil
}

func (d *Deps) botHost(ctx context.Context, id string) (string, error) {
	return botHost(ctx, d.read, id)
}

func botHost(ctx context.Context, read func(func(db.CoreConn) error) error, id string) (string, error) {
	var h string
	err := read(func(q db.CoreConn) error {
		var err error
		h, err = db.BotHost(ctx, q, id)
		return err
	})
	return h, err
}

func (d *Deps) activeRun(ctx context.Context, bot string) (*db.Run, error) {
	return activeRun(ctx, d.read, bot)
}

func activeRun(ctx context.Context, read func(func(db.CoreConn) error) error, bot string) (*db.Run, error) {
	var r *db.Run
	err := read(func(q db.CoreConn) error {
		var err error
		r, err = db.ActiveRun(ctx, q, bot)
		return err
	})
	return r, err
}

func (d *Deps) refusesBotPrincipal(ctx context.Context, bot string) bool {
	caged := true
	if err := d.read(func(q db.CoreConn) error {
		var err error
		caged, err = db.IsCaged(ctx, q, bot)
		return err
	}); err != nil {
		return true
	}
	return caged
}

func nonEmpty(p *string) bool { return p != nil && *p != "" }

func (d *Deps) AuthenticateChild(ctx context.Context, id, token string) (*ChildPrincipal, int) {
	if d.ready() != nil {
		return nil, http.StatusServiceUnavailable
	}
	return verifyChild(ctx, d.read, d.Herdr, id, token, func(stmt string) int {
		if err := d.exec(ctx, stmt, id); err != nil {
			return http.StatusServiceUnavailable
		}
		return http.StatusUnauthorized
	})
}

func VerifyChild(ctx context.Context, q db.CoreConn, agents HerdrAgents, id, token string) (*ChildPrincipal, int) {
	return verifyChild(ctx, func(read func(db.CoreConn) error) error { return read(q) }, agents, id, token,
		func(string) int { return http.StatusUnauthorized })
}

func verifyChild(ctx context.Context, read func(func(db.CoreConn) error) error, herdr HerdrAgents, id, token string, revoke func(string) int) (*ChildPrincipal, int) {
	var hash, parentID, state, expiresAt, host, session, paneID string
	var childID, runID sql.NullString
	var found bool
	if err := read(func(q db.CoreConn) error {
		var err error
		found, err = scanOne(ctx, q, sqlChildCredential, []any{id}, &hash, &parentID, &state, &expiresAt, &host, &session, &childID, &runID, &paneID)
		return err
	}); err != nil {
		return nil, http.StatusServiceUnavailable
	}
	if !found {
		return nil, http.StatusUnauthorized
	}
	if token == "" || !agentrelay.CtEq(hash, HashChildToken(token)) {
		return nil, http.StatusUnauthorized
	}
	if state == "pending" {
		if cmpTS(expiresAt, db.Now()) > 0 {
			return nil, http.StatusConflict
		}
		return nil, revoke(sqlRevokePending)
	}
	if state != "active" || !childID.Valid || !runID.Valid {
		return nil, http.StatusUnauthorized
	}
	parent, err := loadSpawnBot(ctx, read, parentID)
	if err != nil {
		return nil, http.StatusServiceUnavailable
	}
	if parent == nil || parent.DeletedAt != nil {
		return nil, http.StatusUnauthorized
	}
	child, err := loadSpawnBot(ctx, read, childID.String)
	if err != nil {
		return nil, http.StatusServiceUnavailable
	}
	if child == nil || child.DeletedAt != nil || child.ManagedBy != "child" || child.ParentBotID == nil || *child.ParentBotID != parentID {
		return nil, http.StatusUnauthorized
	}
	current, err := botHost(ctx, read, child.ID)
	if err != nil {
		return nil, http.StatusServiceUnavailable
	}
	if current != host {
		return nil, revoke(sqlRevokeCredential)
	}
	run, err := activeRun(ctx, read, child.ID)
	if err != nil {
		return nil, http.StatusServiceUnavailable
	}
	if run == nil || run.ID != runID.String || run.PaneID == nil || *run.PaneID != paneID || run.HerdrSession == nil || *run.HerdrSession != session {
		return nil, http.StatusUnauthorized
	}
	if !nonEmpty(run.TerminalID) && !nonEmpty(run.NativeSessionID) {
		return nil, http.StatusServiceUnavailable
	}
	if herdr == nil {
		return nil, http.StatusServiceUnavailable
	}
	actx, cancel := context.WithTimeout(ctx, herdrProbeTimeout)
	agents, fenceCurrent, err := herdr.AgentList(actx, host, session)
	cancel()
	if err != nil || !fenceCurrent {
		return nil, http.StatusServiceUnavailable
	}
	var observed *ChildAgent
	for i := range agents {
		if agents[i].PaneID != paneID {
			continue
		}
		if observed != nil {
			return nil, http.StatusServiceUnavailable
		}
		observed = &agents[i]
	}
	mismatch, proven := observed == nil, false
	if observed != nil {
		for _, pair := range [][2]*string{{run.TerminalID, observed.TerminalID}, {run.NativeSessionID, observed.NativeSessionID}} {
			if nonEmpty(pair[0]) && nonEmpty(pair[1]) {
				if *pair[0] == *pair[1] {
					proven = true
				} else {
					mismatch = true
				}
			}
		}
	}
	if mismatch {
		return nil, revoke(sqlRevokeCredential)
	}
	if !proven {
		return nil, http.StatusServiceUnavailable
	}
	return &ChildPrincipal{ChildID: child.ID, ParentID: parentID}, 0
}
