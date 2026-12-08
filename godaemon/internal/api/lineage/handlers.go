package lineage

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
)

type call struct {
	r         *http.Request
	d         deps.Deps
	rw        *sql.DB
	projectID string
}

type endpoint func(call) (body any, e *apierr.Error, forward bool)

func serve(ep endpoint) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := *deps.Current()
		id := r.PathValue("id")
		if !utf8.ValidString(id) || !utf8.ValidString(r.PathValue("claim_id")) {
			deps.Proxy(w, r)
			return
		}
		rw, err := db.SharedRW(d.DataDir)
		if err != nil {
			slog.Warn("lineage 寫入池開不起來，轉給 Rust", "error", err)
			deps.Proxy(w, r)
			return
		}
		body, e, forward := ep(call{r: r, d: d, rw: rw, projectID: id})
		switch {
		case forward:
			deps.Proxy(w, r)
		case e != nil:
			e.Write(w)
		default:
			apierr.JSON(w, http.StatusOK, body)
		}
	})
}

func (c call) liveProject() *apierr.Error {
	var deleted sql.NullString
	err := c.d.DB.QueryRowContext(c.r.Context(), "SELECT deleted_at FROM projects WHERE id = ?", c.projectID).Scan(&deleted)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && deleted.Valid) {
		return &apierr.Error{Status: http.StatusNotFound, Body: map[string]any{"error": "not_found", "what": "project"}}
	}
	if err != nil {
		return apierr.Upstream(err)
	}
	return nil
}

func write[T any](c call, fn func(context.Context, *sql.Tx) (T, error)) (T, *apierr.Error) {
	var out T
	ctx := c.r.Context()
	err := db.WithWriteTx(ctx, c.rw, func(tx *sql.Tx) error {
		var err error
		out, err = fn(ctx, tx)
		return err
	})
	if err != nil {
		return out, apierr.FromWrite(err)
	}
	return out, nil
}

func (c call) syncTokens(homes []string, session *Session) {
	ctx := c.r.Context()
	for _, home := range homes {
		path := sessionLog(home, session.SessionID)
		if path == "" {
			continue
		}
		if total, contextTokens, ok := promptcache.ReadRolloutTokens(ctx, rolloutFiles, path); ok {
			recordSessionTotal(session.SessionID, total)
			if _, e := write(c, func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return recordRolloutInTx(ctx, tx, c.projectID, session.SessionID, usage{total.Input, total.Cached, total.Output}, contextTokens)
			}); e != nil {
				slog.Warn("lineage rollout token 回寫失敗", "error", e)
			}
		}
		break
	}
	if fresh, err := sessionByID(ctx, c.d.DB, c.projectID, session.SessionID); err == nil && fresh != nil {
		*session = *fresh
	}
}

func decodeSession(r *http.Request) (b sessionBody, ok bool) {
	ok = axumjson.Decode(r, map[string]axumjson.Field{
		"line": {Dst: &b.Line}, "session_id": {Dst: &b.SessionID}, "claim_id": {Dst: &b.ClaimID},
		"role": {Dst: &b.Role}, "kind": {Dst: &b.Kind}, "parent_session_id": {Dst: &b.ParentSessionID},
		"context_tokens": {Dst: &b.ContextTokens}, "input_tokens": {Dst: &b.InputTokens},
		"cached_input_tokens": {Dst: &b.CachedInputTokens}, "output_tokens": {Dst: &b.OutputTokens},
		"last_api_at": {Dst: &b.LastAPIAt}, "head_sha": {Dst: &b.HeadSHA}, "summary": {Dst: &b.Summary},
	})
	return b, ok
}

func create(c call) (any, *apierr.Error, bool) {
	b, ok := decodeSession(c.r)
	if !ok {
		return nil, nil, true
	}
	if e := c.liveProject(); e != nil {
		return nil, e, false
	}
	in, e, unsure := parseSession(b, false)
	if e != nil || unsure {
		return nil, e, unsure
	}
	if in.claimID != nil {
		return nil, invalid("claim_id", "only supported on advance"), false
	}
	if in.sessionID == nil {
		return nil, invalid("session_id", idRule), false
	}
	homes, known := rolloutHomes(c.r.Context(), c.d.DB, c.d.DataDir, c.projectID, *in.sessionID)
	if !known {
		return nil, nil, true
	}
	session, e := write(c, func(ctx context.Context, tx *sql.Tx) (Session, error) {
		return createInTx(ctx, tx, c.projectID, in.line, *in.sessionID, in.fields)
	})
	if e != nil {
		return nil, e, false
	}
	c.syncTokens(homes, &session)
	return map[string]any{"session": session}, nil, false
}

func advance(c call) (any, *apierr.Error, bool) {
	b, ok := decodeSession(c.r)
	if !ok {
		return nil, nil, true
	}
	if e := c.liveProject(); e != nil {
		return nil, e, false
	}
	in, e, unsure := parseSession(b, opt(b.ClaimID) != nil)
	if e != nil || unsure {
		return nil, e, unsure
	}
	if in.claimID == nil && in.sessionID == nil {
		return nil, invalid("session_id", idRule), false
	}
	target := ""
	if in.claimID != nil {
		claim, err := claimByID(c.r.Context(), c.d.DB, c.projectID, *in.claimID)
		if err != nil {
			return nil, apierr.Upstream(err), false
		}
		if claim != nil {
			target, _ = claimTarget(*claim, in.sessionID)
		}
	} else {
		target = *in.sessionID
	}
	homes, known := rolloutHomes(c.r.Context(), c.d.DB, c.d.DataDir, c.projectID, target)
	if !known {
		return nil, nil, true
	}
	done, e := write(c, func(ctx context.Context, tx *sql.Tx) (Advanced, error) {
		if in.claimID != nil {
			return advanceWithClaimInTx(ctx, tx, c.projectID, in.line, *in.claimID, in.sessionID, in.fields)
		}
		return advanceInTx(ctx, tx, c.projectID, in.line, *in.sessionID, in.fields, db.Now())
	})
	if e != nil {
		return nil, e, false
	}
	c.syncTokens(homes, &done.Session)
	return done, nil, false
}

func claim(c call) (any, *apierr.Error, bool) {
	var line, mode string
	var backup, work *string
	if !axumjson.Decode(c.r, map[string]axumjson.Field{
		"line": {Dst: &line, Required: true}, "mode": {Dst: &mode, Required: true},
		"backup_session_id": {Dst: &backup}, "work_session_id": {Dst: &work},
	}) {
		return nil, nil, true
	}
	if e := c.liveProject(); e != nil {
		return nil, e, false
	}
	line, mode = strings.TrimSpace(line), strings.TrimSpace(mode)
	if !ValidLine(line) {
		return nil, invalid("line", lineRule), false
	}
	if mode != "resume" && mode != "fork" {
		return nil, invalid("mode", "resume or fork"), false
	}
	backup, work = opt(backup), opt(work)
	if backup != nil && !validSessionID(*backup) {
		return nil, invalid("backup_session_id", idRule), false
	}
	if work != nil && !validSessionID(*work) {
		return nil, invalid("work_session_id", idRule), false
	}
	claimed, e := write(c, func(ctx context.Context, tx *sql.Tx) (Claimed, error) {
		return claimInTx(ctx, tx, c.projectID, line, mode, nil, backup, work)
	})
	return claimed, e, false
}

func (c call) claimID() (string, *apierr.Error) {
	id := strings.TrimSpace(c.r.PathValue("claim_id"))
	if !validSessionID(id) {
		return "", invalid("claim_id", idRule)
	}
	return id, nil
}

func setWorkSession(c call) (any, *apierr.Error, bool) {
	var work string
	if !axumjson.Decode(c.r, map[string]axumjson.Field{"work_session_id": {Dst: &work, Required: true}}) {
		return nil, nil, true
	}
	if e := c.liveProject(); e != nil {
		return nil, e, false
	}
	claimID, e := c.claimID()
	if e != nil {
		return nil, e, false
	}
	work = strings.TrimSpace(work)
	if !validSessionID(work) {
		return nil, invalid("work_session_id", idRule), false
	}
	updated, e := write(c, func(ctx context.Context, tx *sql.Tx) (Claim, error) {
		return setWorkSessionInTx(ctx, tx, c.projectID, claimID, work)
	})
	return map[string]any{"claim": updated}, e, false
}

func abandon(c call) (any, *apierr.Error, bool) {
	if e := c.liveProject(); e != nil {
		return nil, e, false
	}
	claimID, e := c.claimID()
	if e != nil {
		return nil, e, false
	}
	updated, e := write(c, func(ctx context.Context, tx *sql.Tx) (Claim, error) {
		return abandonInTx(ctx, tx, c.projectID, claimID)
	})
	var backup *string
	if updated.Mode == "resume" {
		backup = updated.BackupSessionID
	}
	return map[string]any{"claim": updated, "backup_session_id": backup}, e, false
}

func retire(c call) (any, *apierr.Error, bool) {
	var sessionID string
	if !axumjson.Decode(c.r, map[string]axumjson.Field{"session_id": {Dst: &sessionID, Required: true}}) {
		return nil, nil, true
	}
	if e := c.liveProject(); e != nil {
		return nil, e, false
	}
	sessionID = strings.TrimSpace(sessionID)
	if !validSessionID(sessionID) {
		return nil, invalid("session_id", idRule), false
	}
	session, e := write(c, func(ctx context.Context, tx *sql.Tx) (Session, error) {
		return retireInTx(ctx, tx, c.projectID, sessionID)
	})
	return map[string]any{"session": session}, e, false
}

func init() {
	const base = "/api/projects/{id}/lineage"
	for _, rt := range []struct {
		method, path string
		ep           endpoint
	}{
		{http.MethodPost, base, create},
		{http.MethodPost, base + "/advance", advance},
		{http.MethodPost, base + "/retire", retire},
		{http.MethodPost, base + "/claim", claim},
		{http.MethodPatch, base + "/claim/{claim_id}", setWorkSession},
		{http.MethodPost, base + "/claim/{claim_id}/abandon", abandon},
	} {
		deps.RouteWrite(rt.method, rt.path, "lineage", deps.UserAndProxiedBot, serve(rt.ep))
	}
}
