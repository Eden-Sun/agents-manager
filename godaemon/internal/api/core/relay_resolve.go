package core

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relaypolicy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

const (
	relayRunningCandidatesSQL = "SELECT b.id,r.id,r.agent_name,r.pane_id,b.name FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id WHERE r.state='running' AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND p.host=? AND COALESCE(r.herdr_session,?)=? AND (r.pane_id=? OR r.agent_name=? OR b.name=?)"
	relayMemberCandidatesSQL  = "SELECT b.id,r.id,r.agent_name,r.pane_id,b.name FROM bots b JOIN projects p ON p.id=b.project_id LEFT JOIN runs r ON r.bot_id=b.id AND r.state='running' WHERE b.project_id=(SELECT project_id FROM bots WHERE id=?) AND b.name=? AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL"
	relayAgentCandidatesSQL   = "SELECT b.id,r.id,r.agent_name,r.pane_id,b.name FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id WHERE r.state='running' AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND r.agent_name=?"
	relayChildPendingMessage  = "找不到目標；剛啟動的 child 約數秒內會被認領，請稍後重試"
	relayAgmAlias             = "agm"
	relayBotTargetMessage     = "no live bot has this id or agent name; address a bot by its id (bot:<id>, see `agm peers`) or use bot:agm to reach AGM"
	relayNoAgmMessage         = "no AGM bot is registered on this daemon; address a bot by its id (bot:<id>)"
)

type ClusterSource interface {
	SenderScope(ctx context.Context, sender db.Bot) (*expertcluster.Scope, error)
	ProjectClusters(ctx context.Context, projectID string) ([]expertcluster.Cluster, error)
	ProjectExecutors(ctx context.Context, projectID string) ([]expertcluster.Member, error)
}

type HostSessions interface {
	SessionForHost(ctx context.Context, host string) (string, bool)
}

type HostReconciler interface {
	ReconcileHostThrottled(ctx context.Context, host string) (bool, error)
}

type relayCandidate struct {
	bot   string
	run   *string
	agent *string
	pane  *string
	name  string
}

func init() {
	deps.RouteGroup("/api/relay/resolve", Group, deps.UserAndBot, ready(relayViews(relayResolvePorts, resolveRelayTarget)))
}

func policyErr(err error) error {
	var pe *relay.PolicyError
	if !errors.As(err, &pe) {
		return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	switch pe.Kind {
	case relay.DenyDenied:
		return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": pe.Reason}}
	case relay.DenyMemberDisabled:
		return &ports.LcError{Kind: ports.LcForbidden, Body: relaypolicy.MemberDisabledBody(pe.Reason)}
	case relay.DenyUnavailable:
	}
	return &ports.LcError{Kind: ports.LcUpstream, Message: pe.Reason}
}

func checkRelayPolicy(ctx context.Context, rt *Runtime, from, to string) error {
	if err := rt.Policy.PromptAllowed(ctx, from, to, relay.AdmitNewRequest); err != nil {
		return policyErr(err)
	}
	return nil
}

func forbiddenBody(body map[string]any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: body}
}

func upstreamErr(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
}

func resolveRelayTarget(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var target string
	if !decodeQuery(w, r, axumjson.Need("target", &target)) {
		return
	}
	sender, ok := principal(r).CallerBot()
	if !ok {
		writeErr(w, bad("relay resolution requires a bot principal"))
		return
	}
	out, err := resolveTarget(r.Context(), rt, sender, target)
	if err != nil {
		writeErr(w, err)
		return
	}
	apierr.JSON(w, http.StatusOK, out)
}

func (rt *Runtime) activeRun(ctx context.Context, bot string) (*db.Run, error) {
	var run *db.Run
	err := rt.Store.Read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(ctx, q, bot)
		return err
	})
	return run, err
}

func (rt *Runtime) liveBot(ctx context.Context, id string) (*db.Bot, error) {
	var b *db.Bot
	err := rt.Store.Read(func(q db.CoreConn) (err error) {
		b, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	if err != nil || b == nil || b.DeletedAt != nil {
		return nil, err
	}
	return b, nil
}

func targetReply(ctx context.Context, rt *Runtime, bot string) (map[string]any, error) {
	run, err := rt.activeRun(ctx, bot)
	if err != nil {
		return nil, upstreamErr(err)
	}
	out := map[string]any{"to_bot_id": bot, "to_run_id": nil, "to_agent": nil}
	if run != nil {
		out["to_run_id"] = run.ID
		out["to_agent"] = run.AgentName
	}
	return out, nil
}

func resolveTarget(ctx context.Context, rt *Runtime, sender, target string) (map[string]any, error) {
	if name, ok := strings.CutPrefix(target, "bot:cluster:"); ok {
		return resolveClusterTarget(ctx, rt, sender, name)
	}
	if selector, ok := strings.CutPrefix(target, "bot:auto:"); ok {
		return resolveAutoTarget(ctx, rt, sender, selector)
	}
	if id, ok := strings.CutPrefix(target, "bot:"); ok {
		return resolveBotTarget(ctx, rt, sender, id)
	}
	return resolveNamedTarget(ctx, rt, sender, target)
}

func relayNotFound(what, message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFoundValue, Body: map[string]any{"error": "not_found", "what": what, "message": message}}
}

func resolveBotTarget(ctx context.Context, rt *Runtime, sender, id string) (map[string]any, error) {
	if id == sender {
		return nil, bad("relay_self")
	}
	b, err := rt.liveBot(ctx, id)
	if err != nil {
		return nil, upstreamErr(err)
	}
	if b == nil && id == relayAgmAlias {
		var agm string
		var found bool
		if err := rt.Store.Read(func(q db.CoreConn) (err error) {
			agm, _, found, err = db.AgmBot(ctx, q)
			return err
		}); err != nil {
			return nil, upstreamErr(err)
		}
		if !found {
			return nil, relayNotFound("agm", relayNoAgmMessage)
		}
		if agm == sender {
			return nil, bad("relay_self")
		}
		if err := checkRelayPolicy(ctx, rt, sender, agm); err != nil {
			return nil, err
		}
		return targetReply(ctx, rt, agm)
	}
	if b == nil {
		var candidates []relayCandidate
		if err := rt.Store.Read(func(q db.CoreConn) (err error) {
			candidates, err = scanCandidates(ctx, q, relayAgentCandidatesSQL, id)
			return err
		}); err != nil {
			return nil, upstreamErr(err)
		}
		for _, c := range candidates {
			if c.bot == sender {
				return nil, bad("relay_self")
			}
		}
		return pickCandidate(ctx, rt, sender, candidates, relayBotTargetMessage)
	}
	if err := checkRelayPolicy(ctx, rt, sender, b.ID); err != nil {
		return nil, err
	}
	return targetReply(ctx, rt, b.ID)
}

func resolveNamedTarget(ctx context.Context, rt *Runtime, sender, target string) (map[string]any, error) {
	var host string
	if err := rt.Store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, sender)
		return err
	}); err != nil {
		return nil, upstreamErr(err)
	}
	candidates, err := relayNameCandidates(ctx, rt, host, sender, target)
	if err != nil {
		return nil, err
	}
	senderRun, err := rt.activeRun(ctx, sender)
	if err != nil {
		return nil, upstreamErr(err)
	}
	childOfSender := false
	if senderRun != nil && senderRun.AgentName != nil {
		rest, ok := strings.CutPrefix(target, *senderRun.AgentName)
		childOfSender = ok && strings.HasPrefix(rest, "-")
	}
	if len(candidates) == 0 && childOfSender {
		if _, err := rt.Reconcile.ReconcileHostThrottled(ctx, host); err != nil {
			slog.Warn("immediate reconcile for a just-started child failed", "host", host, "error", err)
		}
		if candidates, err = relayNameCandidates(ctx, rt, host, sender, target); err != nil {
			return nil, err
		}
	}
	return pickCandidate(ctx, rt, sender, candidates, relayChildPendingMessage)
}

func pickCandidate(ctx context.Context, rt *Runtime, sender string, candidates []relayCandidate, missing string) (map[string]any, error) {
	var rows []relayCandidate
	var denied map[string]any
	for _, c := range candidates {
		err := rt.Policy.PromptAllowed(ctx, sender, c.bot, relay.AdmitNewRequest)
		if err == nil {
			rows = append(rows, c)
			continue
		}
		lc := policyErr(err).(*ports.LcError)
		if lc.Kind == ports.LcUpstream {
			return nil, lc
		}
		if denied == nil {
			denied = lc.Body
		}
	}
	switch {
	case len(rows) == 0 && denied != nil:
		return nil, forbiddenBody(denied)
	case len(rows) == 0:
		return nil, relayNotFound("relay target", missing)
	case len(rows) != 1:
		list := make([]map[string]any, 0, len(rows))
		for _, c := range rows {
			list = append(list, map[string]any{"name": c.name, "bot_id": c.bot})
		}
		return nil, &ports.LcError{Kind: ports.LcConflict, Body: map[string]any{"error": "ambiguous_relay_target", "candidates": list}}
	}
	c := rows[0]
	agent := c.agent
	if agent == nil {
		agent = c.pane
	}
	return map[string]any{"to_bot_id": c.bot, "to_run_id": c.run, "to_agent": agent}, nil
}

func scanCandidates(ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]relayCandidate, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []relayCandidate
	for rows.Next() {
		var c relayCandidate
		if err := rows.Scan(db.StrictDests(&c.bot, &c.run, &c.agent, &c.pane, &c.name)...); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func relayNameCandidates(ctx context.Context, rt *Runtime, host, sender, target string) ([]relayCandidate, error) {
	fallback, ok := rt.Sessions.SessionForHost(ctx, host)
	if !ok {
		return nil, notFound("host session")
	}
	senderRun, err := rt.activeRun(ctx, sender)
	if err != nil {
		return nil, upstreamErr(err)
	}
	session := fallback
	if senderRun != nil && senderRun.HerdrSession != nil {
		session = *senderRun.HerdrSession
	}
	var candidates []relayCandidate
	err = rt.Store.Read(func(q db.CoreConn) error {
		var err error
		if candidates, err = scanCandidates(ctx, q, relayRunningCandidatesSQL, host, fallback, session, target, target, target); err != nil {
			return err
		}
		members, err := scanCandidates(ctx, q, relayMemberCandidatesSQL, sender, target)
		if err != nil {
			return err
		}
		for _, m := range members {
			seen := false
			for _, c := range candidates {
				seen = seen || c.bot == m.bot
			}
			if !seen {
				candidates = append(candidates, m)
			}
		}
		if len(candidates) == 0 {
			candidates, err = scanCandidates(ctx, q, relayAgentCandidatesSQL, target)
		}
		return err
	})
	if err != nil {
		return nil, upstreamErr(err)
	}
	return candidates, nil
}

func senderScope(ctx context.Context, rt *Runtime, sender string) (*db.Bot, *expertcluster.Scope, error) {
	from, err := rt.liveBot(ctx, sender)
	if err != nil {
		return nil, nil, upstreamErr(err)
	}
	if from == nil {
		return nil, nil, notFound("relay sender")
	}
	scope, err := rt.Cluster.SenderScope(ctx, *from)
	if err != nil {
		return nil, nil, upstreamErr(err)
	}
	if scope == nil {
		return nil, nil, forbiddenBody(map[string]any{"error": "forbidden", "reason": "cluster_manager_only"})
	}
	return from, scope, nil
}

func dispatchable(m expertcluster.Member) bool { return m.ManagerUse && !m.QuotaBlocked }

func clusterReply(ctx context.Context, rt *Runtime, sender, bot, cluster string, idle bool) (map[string]any, error) {
	if err := checkRelayPolicy(ctx, rt, sender, bot); err != nil {
		return nil, err
	}
	out, err := targetReply(ctx, rt, bot)
	if err != nil {
		return nil, err
	}
	out["cluster"] = cluster
	out["cluster_idle"] = idle
	return out, nil
}

func resolveClusterTarget(ctx context.Context, rt *Runtime, sender, name string) (map[string]any, error) {
	from, scope, err := senderScope(ctx, rt, sender)
	if err != nil {
		return nil, err
	}
	clusters, err := rt.Cluster.ProjectClusters(ctx, from.ProjectID)
	if err != nil {
		return nil, upstreamErr(err)
	}
	var full *expertcluster.Cluster
	for i := range clusters {
		if clusters[i].Name == name {
			full = &clusters[i]
			break
		}
	}
	if full == nil {
		return nil, notFound("cluster")
	}
	cluster := full.Restricted(*scope)
	if len(cluster.Members) == 0 {
		return nil, forbiddenBody(map[string]any{"error": "forbidden", "reason": "cluster_not_dispatchable", "message": "這個群集沒有你可以直接派工的執行者：請改送管理者"})
	}
	if m := cluster.PickBest(nil); m != nil {
		return clusterReply(ctx, rt, sender, m.ID, name, true)
	}
	chosen := ""
	if m := cluster.PickToStart(); m != nil {
		chosen = m.ID
	}
	if chosen == "" {
		chosen = leastQueued(cluster.Members, func(m expertcluster.Member) bool { return dispatchable(m) && (m.Running || m.Starting) })
	}
	if chosen == "" {
		chosen = leastQueued(cluster.Members, dispatchable)
	}
	if chosen == "" {
		if out, ok := agyFallbackMember(ctx, rt, sender, cluster.Members); ok {
			return out, nil
		}
		return nil, forbiddenBody(map[string]any{"error": "member_not_dispatchable", "message": "群集沒有可派工的成員：成員可能已停用或額度不足", "sent": false})
	}
	return clusterReply(ctx, rt, sender, chosen, name, false)
}

func leastQueued(members []expertcluster.Member, keep func(expertcluster.Member) bool) string {
	best, bestQueue := "", 0
	for _, m := range members {
		if !keep(m) {
			continue
		}
		if best == "" || m.Queue < bestQueue || (m.Queue == bestQueue && m.ID < best) {
			best, bestQueue = m.ID, m.Queue
		}
	}
	return best
}

func resolveAutoTarget(ctx context.Context, rt *Runtime, sender, selector string) (map[string]any, error) {
	target, ok := expertcluster.ParseAutoTarget("auto:" + selector)
	if !ok {
		return nil, bad("auto tier 必須是 cheap、standard 或 strong")
	}
	from, scope, err := senderScope(ctx, rt, sender)
	if err != nil {
		return nil, err
	}
	all, err := rt.Cluster.ProjectExecutors(ctx, from.ProjectID)
	if err != nil {
		return nil, upstreamErr(err)
	}
	var members []expertcluster.Member
	for _, m := range all {
		if expertcluster.TierOf(m.Kind, m.TierModel()) == target.Tier && scope.Allows(m.ID) {
			members = append(members, m)
		}
	}
	if len(members) == 0 {
		return nil, notFound("auto executor")
	}
	cluster := "auto:" + target.Tier
	if target.Track != nil {
		cluster += ":" + *target.Track
	}
	out, err := chooseAutoMember(ctx, rt, sender, cluster, members, target.Track)
	if err == nil {
		recordAutoPick(ctx, rt, sender, from.ProjectID, "bot:auto:"+selector, out, members, target.Track)
	}
	return out, err
}

func chooseAutoMember(ctx context.Context, rt *Runtime, sender, cluster string, members []expertcluster.Member, track *string) (map[string]any, error) {
	if m := expertcluster.PickAutoMember(members, track); m != nil {
		return clusterReply(ctx, rt, sender, m.ID, cluster, true)
	}
	chosen := ""
	if m := expertcluster.PickToStartMember(members); m != nil {
		chosen = m.ID
	}
	if chosen == "" {
		chosen = leastQueued(members, func(m expertcluster.Member) bool { return dispatchable(m) && (m.Running || m.Starting) })
	}
	if chosen == "" {
		chosen = leastQueued(members, dispatchable)
	}
	if chosen == "" {
		if out, ok := agyFallbackMember(ctx, rt, sender, members); ok {
			return out, nil
		}
		return nil, forbiddenBody(map[string]any{"error": "member_not_dispatchable", "message": "沒有可派工的成員：成員可能已停用或額度不足", "sent": false})
	}
	return clusterReply(ctx, rt, sender, chosen, cluster, false)
}

func agyFallbackMember(ctx context.Context, rt *Runtime, sender string, members []expertcluster.Member) (map[string]any, bool) {
	fb, ok := rt.Cluster.(AgyClaudeFallbacks)
	if !ok {
		return nil, false
	}
	for _, m := range members {
		if m.Kind != "agy" || !m.ManagerUse || pickrules.ReasonOf(m.BlockDrop) != pickrules.BlockQuota {
			continue
		}
		got, err := fb.AgyClaudeFallback(ctx, m.ID)
		if err != nil || got == nil || got.To == "" {
			continue
		}
		if checkRelayPolicy(ctx, rt, sender, m.ID) != nil {
			continue
		}
		out, err := targetReply(ctx, rt, m.ID)
		if err != nil {
			return nil, false
		}
		return out, true
	}
	return nil, false
}
