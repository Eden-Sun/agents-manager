package lineage

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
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
		rw, err := db.SharedRW(d.DataDir)
		if err != nil {
			slog.Warn("lineage 寫入池開不起來", "error", err)
			deps.Fail(w, r, err)
			return
		}
		body, e, forward := ep(call{r: r, d: d, rw: rw, projectID: r.PathValue("id")})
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

func serveBody[B any](ep func(call, B) (any, *apierr.Error, bool)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b B
		if !axumbody.Read(w, r, &b) {
			return
		}
		serve(func(c call) (any, *apierr.Error, bool) { return ep(c, b) }).ServeHTTP(w, r)
	})
}

func (c call) writer() (holder *string, e *apierr.Error) {
	ctx := c.r.Context()
	p, _ := auth.FromContext(ctx)
	if holder, e = requireWriter(ctx, c.d.DB, p, c.projectID); e != nil {
		return nil, e
	}
	_, e = liveProject(ctx, c.d.DB, c.projectID)
	return holder, e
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

func create(c call, b sessionBody) (any, *apierr.Error, bool) {
	if _, e := c.writer(); e != nil {
		return nil, e, false
	}
	in, e := parseSession(b, false)
	if e != nil {
		return nil, e, false
	}
	if in.claimID != nil {
		return nil, invalid("claim_id", "only supported on advance"), false
	}
	if in.sessionID == nil {
		return nil, invalid("session_id", idRule), false
	}
	homes, proven, known := rolloutHomes(c.r.Context(), c.d.DB, c.d.DataDir, c.projectID, *in.sessionID)
	if !known {
		return nil, nil, true
	}
	session, e := write(c, func(ctx context.Context, tx *sql.Tx) (Session, error) {
		return createInTx(ctx, tx, c.projectID, in.line, *in.sessionID, in.fields)
	})
	if e != nil {
		return nil, e, false
	}
	if proven {
		c.syncTokens(homes, &session)
	}
	return map[string]any{"session": replyOf(session, proven)}, nil, false
}

func advance(c call, b sessionBody) (any, *apierr.Error, bool) {
	if _, e := c.writer(); e != nil {
		return nil, e, false
	}
	in, e := parseSession(b, opt(b.ClaimID) != nil)
	if e != nil {
		return nil, e, false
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
	homes, proven, known := rolloutHomes(c.r.Context(), c.d.DB, c.d.DataDir, c.projectID, target)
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
	if proven {
		c.syncTokens(homes, &done.Session)
	}
	return advancedReply{Session: replyOf(done.Session, proven), Retired: done.Retired, Claim: done.Claim}, nil, false
}

const ownershipUnproven = "ownership_unproven"

type sessionReply struct {
	Session
	InputTokens       *int64 `json:"input_tokens"`
	CachedInputTokens *int64 `json:"cached_input_tokens"`
	OutputTokens      *int64 `json:"output_tokens"`
	TokensWithheld    string `json:"tokens_withheld,omitempty"`
}

type advancedReply struct {
	Session sessionReply `json:"session"`
	Retired *Session     `json:"retired"`
	Claim   *Claim       `json:"claim,omitempty"`
}

func replyOf(s Session, proven bool) sessionReply {
	if !proven {
		return sessionReply{Session: s, TokensWithheld: ownershipUnproven}
	}
	in, cached, out := s.InputTokens, s.CachedInputTokens, s.OutputTokens
	return sessionReply{Session: s, InputTokens: &in, CachedInputTokens: &cached, OutputTokens: &out}
}

func claim(c call, b claimBody) (any, *apierr.Error, bool) {
	holder, e := c.writer()
	if e != nil {
		return nil, e, false
	}
	line, mode := strings.TrimSpace(b.Line), strings.TrimSpace(b.Mode)
	if !ValidLine(line) {
		return nil, invalid("line", lineRule), false
	}
	if mode != "resume" && mode != "fork" {
		return nil, invalid("mode", "resume or fork"), false
	}
	backup, work := opt(b.BackupSessionID), opt(b.WorkSessionID)
	if backup != nil && !validSessionID(*backup) {
		return nil, invalid("backup_session_id", idRule), false
	}
	if work != nil && !validSessionID(*work) {
		return nil, invalid("work_session_id", idRule), false
	}
	claimed, e := write(c, func(ctx context.Context, tx *sql.Tx) (Claimed, error) {
		return claimInTx(ctx, tx, c.projectID, line, mode, holder, backup, work)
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

func setWorkSession(c call, b workSessionBody) (any, *apierr.Error, bool) {
	if _, e := c.writer(); e != nil {
		return nil, e, false
	}
	claimID, e := c.claimID()
	if e != nil {
		return nil, e, false
	}
	work := strings.TrimSpace(b.WorkSessionID)
	if !validSessionID(work) {
		return nil, invalid("work_session_id", idRule), false
	}
	updated, e := write(c, func(ctx context.Context, tx *sql.Tx) (Claim, error) {
		return setWorkSessionInTx(ctx, tx, c.projectID, claimID, work)
	})
	return map[string]any{"claim": updated}, e, false
}

func abandon(c call) (any, *apierr.Error, bool) {
	if _, e := c.writer(); e != nil {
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

func retire(c call, b retireBody) (any, *apierr.Error, bool) {
	if _, e := c.writer(); e != nil {
		return nil, e, false
	}
	sessionID := strings.TrimSpace(b.SessionID)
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
		h            http.Handler
	}{
		{http.MethodPost, base, serveBody(create)},
		{http.MethodPost, base + "/advance", serveBody(advance)},
		{http.MethodPost, base + "/retire", serveBody(retire)},
		{http.MethodPost, base + "/claim", serveBody(claim)},
		{http.MethodPatch, base + "/claim/{claim_id}", serveBody(setWorkSession)},
		{http.MethodPost, base + "/claim/{claim_id}/abandon", serve(abandon)},
	} {
		deps.RouteWrite(rt.method, rt.path, Group, deps.UserAndBot, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if axumbody.Path(w, r, "id", "claim_id") {
				rt.h.ServeHTTP(w, r)
			}
		}))
	}
}
