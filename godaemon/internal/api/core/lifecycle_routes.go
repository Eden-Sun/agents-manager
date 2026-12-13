package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	forkedSessionSQL  = "SELECT native_session_id FROM runs WHERE id = ?"
	resumeOutcomeSQL  = "SELECT resume_session_id, resume_outcome, native_session_id FROM runs WHERE id = ?"
	childRestartError = "子 agent 一律由父 bot 用 herdr 重開；被軟刪的先 POST /api/bots/{id}/restore（§10.4a）"
)

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/start", group, deps.UserAndBot, whenLifecycleWired(serve(startBotRoute)))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/restart", group, deps.UserAndBot, whenLifecycleWired(serve(restartBotRoute)))
}

func whenLifecycleWired(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rt := runtime.Load(); rt != nil {
			err := lifecycleReady(rt)
			if gate, ok := rt.Bots.(BotLifecycleGate); err == nil && ok {
				err = gate.LifecycleGate()
			}
			if err != nil {
				slog.Info("bot start/restart stays on Rust: the Go lifecycle is not fully wired", "path", r.URL.Path, "missing", err)
				deps.Proxy(w, r)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

type startQuery struct {
	resume, session, expectedRunID, apiSessionID, apiGeneration *string
}

func validPlainSession(s string) bool {
	if len(s) > 128 {
		return false
	}
	return strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.") == ""
}

func resumeOpts(q startQuery) (ports.StartOpts, error) {
	session, hasSession := trimmedNonEmpty(q.session)
	mode, hasMode := trimmedNonEmpty(q.resume)
	switch {
	case !hasMode && hasSession:
		return ports.StartOpts{}, bad("`session` needs `resume=native` or `resume=fork`")
	case !hasMode:
		return ports.StartOpts{ResumeNative: true}, nil
	}
	switch mode {
	case "fresh":
		if hasSession {
			return ports.StartOpts{}, bad("`session` needs `resume=native` or `resume=fork`")
		}
		return ports.StartOpts{}, nil
	case "native":
		opts := ports.StartOpts{ResumeNative: true, ResumeRequired: true}
		if hasSession {
			if !validPlainSession(session) {
				return ports.StartOpts{}, bad("`session` must be a plain session id")
			}
			opts.ResumeSession = &session
		}
		return opts, nil
	case "fork":
		if !hasSession {
			return ports.StartOpts{}, bad("`resume=fork` requires `session`")
		}
		if !validPlainSession(session) {
			return ports.StartOpts{}, bad("`session` must be a plain session id")
		}
		return ports.StartOpts{ForkSession: &session}, nil
	}
	return ports.StartOpts{}, bad(fmt.Sprintf("unknown resume mode `%s` (only `native`, `fresh`, or `fork`)", mode))
}

func startedJSON(ctx context.Context, rt *Runtime, runID string, opts ports.StartOpts) (map[string]any, error) {
	if opts.ForkSession != nil {
		native, _, err := queryOne(ctx, rt.Store, forkedSessionSQL, runID)
		if err != nil {
			return nil, up(err)
		}
		return map[string]any{"run_id": runID, "forked": true, "session_id": nullable(native.String, native.Valid)}, nil
	}
	if !opts.ResumeNative {
		return map[string]any{"run_id": runID}, nil
	}
	var pending, outcome, native *string
	err := rt.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, resumeOutcomeSQL, runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(db.StrictDests(&pending, &outcome, &native)...)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, up(err)
	}
	resumed, sid := pending != nil, pending
	switch strOr(outcome) {
	case "verified":
		resumed, sid = true, native
	case "mismatch":
		resumed, sid = false, nil
	}
	if opts.ExpectedRestartRun != nil && !resumed {
		why := "no_session_id"
		if strOr(outcome) == "mismatch" {
			why = "session_mismatch"
		}
		return nil, conflict("cannot_resume", map[string]any{"resumed": false, "resume_reason": why, "run_id": runID})
	}
	return map[string]any{"run_id": runID, "resumed": resumed, "session_id": strOrNil(sid), "resume_outcome": strOrNil(outcome)}, nil
}

func nullable(s string, ok bool) any {
	if !ok {
		return nil
	}
	return s
}

func refuseChildRestart(ctx context.Context, rt *Runtime, id string) error {
	bot, err := botByID(ctx, rt.Store, id)
	if err != nil {
		return up(err)
	}
	if bot == nil || bot.ParentBotID == nil || *bot.ParentBotID == "" {
		return nil
	}
	return conflict("child_restart_forbidden", map[string]any{"bot_id": id, "parent_bot_id": *bot.ParentBotID, "message": childRestartError})
}

func lifecycleReady(rt *Runtime) error {
	if rt.Store == nil || rt.Emit == nil || rt.Bots == nil {
		return notWired("bot_lifecycle")
	}
	return nil
}

func validAPISession(s string) bool {
	return s != "" && len(s) <= 128 && strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") == ""
}

func startBotRoute(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	var q startQuery
	if err := queryParams(r, axumjson.Option("resume", &q.resume), axumjson.Option("session", &q.session),
		axumjson.Option("api_expected_session_id", &q.apiSessionID), axumjson.Option("api_expected_generation", &q.apiGeneration)); err != nil {
		return nil, err
	}
	if err := lifecycleReady(rt); err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	opts, err := resumeOpts(q)
	if err != nil {
		return nil, err
	}
	bot, err := botByID(ctx, rt.Store, id)
	if err != nil {
		return nil, upMsg("bot_kind_unconfirmed")
	}
	if bot != nil && kinds.IsAPI(bot.Kind) {
		return startAPIBot(ctx, rt, id, q, opts)
	}
	if err := refuseChildRestart(ctx, rt, id); err != nil {
		return nil, err
	}
	return detach(ctx, rt.Tasks, id, func(bg context.Context) (map[string]any, error) {
		woke, err := rt.Bots.WakeIdleSleep(bg, id, "使用者按了啟動")
		if err != nil {
			return nil, upMsg(err.Error())
		}
		if woke {
			run, err := activeRun(bg, rt.Store, id)
			if err != nil {
				return nil, up(err)
			}
			if run == nil {
				return map[string]any{"run_id": nil, "resumed": false}, nil
			}
			return startedJSON(bg, rt, run.ID, ports.StartOpts{ResumeNative: true})
		}
		runID, err := rt.Bots.StartBotWith(bg, id, opts)
		if err != nil {
			return nil, err
		}
		return startedJSON(bg, rt, runID, opts)
	})
}

func startAPIBot(ctx context.Context, rt *Runtime, id string, q startQuery, opts ports.StartOpts) (map[string]any, error) {
	if opts.ForkSession != nil {
		return nil, bad("api_fork_unsupported")
	}
	if opts.ResumeSession != nil {
		return nil, bad("api_native_session_override_unsupported")
	}
	expectedSession, expectedGen := q.apiSessionID, q.apiGeneration
	var mode APIStartMode
	if q.resume != nil && strings.TrimSpace(*q.resume) == "fresh" {
		if principalOf(ctx).Kind != auth.User {
			return nil, forbidden("user_only")
		}
		if expectedSession == nil || !validAPISession(*expectedSession) {
			return nil, bad("api_fresh_target_required")
		}
		gen, err := strconv.ParseInt(strOr(expectedGen), 10, 64)
		if expectedGen == nil || err != nil || gen <= 0 {
			return nil, bad("api_fresh_target_required")
		}
		mode = APIStartMode{Fresh: true, SessionID: *expectedSession, Generation: gen}
	} else {
		if expectedSession != nil || expectedGen != nil {
			return nil, bad("api_fresh_target_requires_fresh")
		}
		mode = APIStartMode{ResumeRequired: opts.ResumeRequired}
	}
	if err := refuseChildRestart(ctx, rt, id); err != nil {
		return nil, err
	}
	res, err := rt.Bots.APINativeStart(ctx, id, mode)
	if err != nil {
		var se *APIStartError
		if !errors.As(err, &se) {
			return nil, err
		}
		switch se.Kind {
		case APIStartUnconfirmed:
			return nil, upMsg("api_native_start_unconfirmed")
		case APIStartClearedButUnconfirmed:
			return nil, upMsg("api_fresh_cleared_start_unconfirmed")
		case APIStartRefused:
			return nil, conflict(se.Reason, map[string]any{"reason": se.Reason})
		case APIStartActiveRun:
			return nil, conflict("api_run_already_active", map[string]any{"reason": "api_run_already_active", "run_id": se.RunID})
		case APIStartModelChanged:
			return nil, conflict("api_model_changed", map[string]any{"reason": "api_model_changed", "checkpoint_model": se.From, "current_model": se.To})
		}
		return nil, err
	}
	return map[string]any{"run_id": res.RunID, "resumed": res.Resumed}, nil
}

func restartBotRoute(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	var q startQuery
	if err := queryParams(r, axumjson.Option("resume", &q.resume), axumjson.Option("session", &q.session),
		axumjson.Option("expected_run_id", &q.expectedRunID)); err != nil {
		return nil, err
	}
	if err := lifecycleReady(rt); err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	opts, err := resumeOpts(q)
	if err != nil {
		return nil, err
	}
	if q.expectedRunID != nil {
		expected := *q.expectedRunID
		if expected == "" || !validPlainSession(expected) || !opts.ResumeRequired || opts.ResumeSession != nil {
			return nil, bad("expected_run_id requires resume=native and the recorded session")
		}
		opts.ExpectedRestartRun = &expected
	}
	if err := refuseChildRestart(ctx, rt, id); err != nil {
		return nil, err
	}
	joined, finish := rt.Bots.AdmitRestart(ctx, id, opts)
	if joined != nil {
		body, err := startedJSON(ctx, rt, *joined, opts)
		if err != nil {
			return nil, err
		}
		body["coalesced"] = true
		return body, nil
	}
	if finish == nil {
		return nil, context.Cause(ctx)
	}
	return detach(ctx, rt.Tasks, id, func(bg context.Context) (map[string]any, error) {
		leading := true
		defer func() {
			if leading {
				finish(nil)
			}
		}()
		runID, err := rt.Bots.RestartBotWith(bg, id, opts)
		if err != nil {
			return nil, err
		}
		leading = false
		finish(&runID)
		body, err := startedJSON(bg, rt, runID, opts)
		if err != nil {
			return nil, err
		}
		rt.Emit("bot_changed", map[string]any{"bot_id": id})
		rt.Bots.ForcedRestartDone(bg, id)
		return body, nil
	})
}
