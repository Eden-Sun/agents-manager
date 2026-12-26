package core

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/relaytitle"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

const (
	relayViaChain = "EXISTS(SELECT 1 FROM chain c JOIN relay_requests p ON p.id=c.anc_id WHERE c.child_id=r.id AND p.from_bot_id=?)"
	relayRowsHead = "WITH RECURSIVE chain(child_id,anc_id,depth) AS (SELECT id,origin_request_id,1 FROM relay_requests WHERE origin_request_id IS NOT NULL " +
		"UNION ALL SELECT c.child_id,p.origin_request_id,c.depth+1 FROM chain c JOIN relay_requests p ON p.id=c.anc_id WHERE p.origin_request_id IS NOT NULL AND c.depth<3) " +
		"SELECT r.id,r.from_bot_id,r.to_bot_id,r.to_run_id,r.to_turn_id,r.state,r.created_at,r.answered_at,r.notified_at,r.notice_turn_id,r.processed_at,r.attempts,r.error,r.redirected_from,r.cluster,r.prompt_text,t.created_at AS turn_created_at,t.status AS turn_status,t.delivery AS turn_delivery,rn.agent_status AS run_agent_status," +
		"(SELECT p.from_bot_id FROM relay_requests p WHERE p.id=r.origin_request_id) AS origin_from_bot_id " +
		"FROM relay_requests r LEFT JOIN turns t ON t.id=r.to_turn_id LEFT JOIN runs rn ON rn.id=r.to_run_id " +
		"WHERE (? IS NULL OR r.from_bot_id=? OR r.to_bot_id=? OR (?=1 AND "
	relayRowsFrom    = ")) AND (? IS NULL OR r.from_bot_id=? OR (?=1 AND "
	relayRowsTo      = ")) AND (? IS NULL OR r.to_bot_id=?) AND (?=0 OR r.state IN ('pending','delivered')) AND (?=0 OR (r.state IN ('pending','delivered') OR (r.state='notified' AND "
	relayRowsTail    = ">=?))) ORDER BY r.created_at DESC"
	relayNotifiedTS  = "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', r.notified_at), r.notified_at)"
	relayRequestsSQL = relayRowsHead + relayViaChain + relayRowsFrom + relayViaChain + relayRowsTo + relayNotifiedTS + relayRowsTail
)

type FollowupViewer interface {
	FollowupView(ctx context.Context, id, from, to string, turn, notifiedAt *string, cfg relay.FollowCfg) map[string]any
}

type relayRequestRow struct {
	id, from, to                                    string
	toRun, toTurn                                   *string
	state, createdAt                                string
	answeredAt, notifiedAt, noticeTurn, processedAt *string
	attempts                                        int64
	err, redirectedFrom, cluster                    *string
	promptText                                      string
	turnCreatedAt, turnStatus, turnDelivery         *string
	runAgentStatus                                  *string
	originFrom                                      *string
}

func init() {
	deps.RouteGroup("/api/relay-requests", Group, deps.UserAndBot, ready(relayViews(relayRequestsPorts, listRelayRequests)))
}

func is(s *string, v string) bool { return s != nil && *s == v }

func activePhase(state string, turnStatus, delivery, agentStatus *string, waiting bool) *string {
	var p string
	switch {
	case state == "pending" && is(turnStatus, "in_flight") && is(delivery, "ok") && is(agentStatus, "blocked"):
		p = "blocked"
	case state == "pending" && is(turnStatus, "in_flight") && is(delivery, "ok"):
		p = "running"
	case state == "pending" && is(turnStatus, "in_flight") && is(delivery, "unknown") && is(agentStatus, "blocked"):
		p = "blocked"
	case state == "pending" && is(turnStatus, "in_flight") && is(delivery, "unknown") && is(agentStatus, "working"):
		p = "running"
	case state == "pending":
		p = "queued"
	case state == "delivered" && is(turnStatus, "queued"):
		p = "queued"
	case state == "delivered" && is(agentStatus, "blocked"):
		p = "blocked"
	case state == "delivered":
		p = "running"
	case state == "notified" && waiting && is(agentStatus, "working"):
		p = "running"
	default:
		return nil
	}
	return &p
}

func flag(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func listRelayRequests(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var from, to, open, activeOnly *string
	if !decodeQuery(w, r, axumjson.Option("from", &from), axumjson.Option("to", &to), axumjson.Option("open", &open), axumjson.Option("active", &activeOnly)) {
		return
	}
	var caller *string
	if id, ok := principal(r).CallerBot(); ok {
		caller = &id
	}
	active := is(activeOnly, "1")
	if active && (from == nil || *from == "") {
		writeErr(w, badValue(map[string]any{"error": "bad_request", "reason": "active_requires_from"}))
		return
	}
	cfg := relay.FollowCfgFromEnv()
	cutoff, ok := relay.WindowCutoff(time.Now(), cfg)
	if !ok {
		slog.Error("relay follow-up window is out of range", "window_sec", cfg.WindowSec)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal", "message": "relay follow-up window is out of range"})
		return
	}
	ctx := r.Context()
	var rows []relayRequestRow
	err := rt.Store.Read(func(cq db.CoreConn) error {
		res, err := cq.QueryContext(ctx, relayRequestsSQL,
			caller, caller, caller, flag(active), caller,
			from, from, flag(active), from,
			to, to,
			flag(is(open, "1")), flag(active), cutoff)
		if err != nil {
			return err
		}
		defer res.Close()
		for res.Next() {
			var x relayRequestRow
			if err := res.Scan(db.StrictDests(&x.id, &x.from, &x.to, &x.toRun, &x.toTurn, &x.state, &x.createdAt, &x.answeredAt, &x.notifiedAt, &x.noticeTurn, &x.processedAt,
				&x.attempts, &x.err, &x.redirectedFrom, &x.cluster, &x.promptText, &x.turnCreatedAt, &x.turnStatus, &x.turnDelivery, &x.runAgentStatus, &x.originFrom)...); err != nil {
				return err
			}
			rows = append(rows, x)
		}
		return res.Err()
	})
	if err != nil {
		writeErr(w, upstreamErr(err))
		return
	}
	for _, x := range rows {
		if x.state != "notified" || x.toTurn == nil || x.notifiedAt == nil {
			continue
		}
		if _, parsed, ok := relay.FollowUntil(*x.notifiedAt, cfg.WindowSec); parsed && !ok {
			slog.Error("relay follow-up window is out of range", "window_sec", cfg.WindowSec, "request", x.id)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal", "message": "relay follow-up window is out of range"})
			return
		}
	}
	out := make([]map[string]any, 0, len(rows))
	for _, x := range rows {
		var followup map[string]any
		if x.state == "notified" {
			followup = rt.Followups.FollowupView(ctx, x.id, x.from, x.to, x.toTurn, x.notifiedAt, cfg)
		}
		waitingBackground := false
		if x.state == "answered" {
			if bw, ok := rt.Followups.(interface {
				WaitingBackground(ctx context.Context, id, from string) bool
			}); ok {
				waitingBackground = bw.WaitingBackground(ctx, x.id, x.to)
			}
		}
		waiting := followup != nil && followup["state"] == "waiting"
		phase := activePhase(x.state, x.turnStatus, x.turnDelivery, x.runAgentStatus, waiting)
		if active && phase == nil {
			continue
		}
		var fv any
		if followup != nil {
			fv = followup
		}
		out = append(out, map[string]any{
			"id": x.id, "from_bot_id": x.from, "to_bot_id": x.to, "to_run_id": x.toRun, "to_turn_id": x.toTurn, "state": x.state,
			"created_at": x.createdAt, "answered_at": x.answeredAt, "notified_at": x.notifiedAt, "notice_turn_id": x.noticeTurn, "processed_at": x.processedAt,
			"attempts": x.attempts, "error": x.err, "redirected_from": x.redirectedFrom, "origin_from_bot_id": x.originFrom,
			"title": relaytitle.Title(x.promptText), "cluster": x.cluster, "work_started_at": x.turnCreatedAt, "phase": phase,
			"followup": fv, "waiting_background": waitingBackground,
		})
	}
	apierr.JSON(w, http.StatusOK, map[string]any{"requests": out})
}
