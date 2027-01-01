package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/attach"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expectreq"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relayauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relaypolicy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type BotPromptPorts struct {
	Starter   MemberStarter
	Claims    ClusterClaimer
	Intercept Interceptor
	Requests  *expectreq.Store
	APICap    APICap
	APIStart  APIStarter
	APIPrompt APIPrompter
}

type ClusterClaimer interface {
	MemberIdle(ctx context.Context, botID string) bool
	ClaimTarget(ctx context.Context, requestID, projectBot, cluster string) (*string, error)
	SkipRefused(requestID, botID string)
}

func (rt *Runtime) botPromptGap(route string) string {
	for _, d := range []struct {
		port any
		what string
	}{
		{rt.Policy, "relay policy"}, {rt.Cluster, "expert cluster"},
		{rt.Starter, "member starter"}, {rt.Claims, "cluster claims"}, {rt.Intercept, "relay interceptor"},
		{rt.Requests, "relay requests"}, {rt.APICap, "api total cap"}, {rt.APIStart, "api native start"},
		{rt.APIPrompt, "api native prompt"},
	} {
		if !portWired(d.port) {
			return d.what
		}
		if gap := routeGap(route, d.port); gap != "" {
			return d.what + ": " + gap
		}
	}
	return ""
}

type Interceptor interface {
	Intercept(ctx context.Context, in responder.Incoming) (map[string]any, error)
}

type APICap interface {
	TotalCapReached(ctx context.Context, kind string) (reached bool, capUSD, spentUSD string, err error)
}

type APIStarter interface {
	NativeStart(ctx context.Context, botID string) (failure *string, err error)
}

type APIPrompter interface {
	APINativePromptTTL(ctx context.Context, bot ports.BotID, text, clientRequestID string, ttlSecs int64, attachmentIDs []string, replyJSON *string) (ports.PromptOut, error)
}

type promptReply struct {
	status int
	body   any
}

func ok200(v any) *promptReply { return &promptReply{http.StatusOK, v} }

func requestReply(status int, id string, turn *string, delivery string, extra map[string]any) *promptReply {
	body := map[string]any{"request_id": id, "turn_id": turn, "message_id": nil, "delivery": delivery}
	for k, v := range extra {
		body[k] = v
	}
	return &promptReply{status, body}
}

func stateReply(id string, turn *string, state string) *promptReply {
	return requestReply(http.StatusOK, id, turn, state, map[string]any{"state": state})
}

func pending(id string, extra map[string]any) *promptReply {
	return requestReply(http.StatusAccepted, id, nil, "pending", extra)
}

func failed(id, reason string) *promptReply {
	return requestReply(http.StatusAccepted, id, nil, "failed", map[string]any{"error": reason})
}

func botUserOnly() *ports.LcError {
	return forbiddenBody(map[string]any{"error": "forbidden", "reason": "user_only"})
}

func visibleHeader(h http.Header, name string) *string {
	v := h.Values(name)
	if len(v) == 0 {
		return nil
	}
	for i := 0; i < len(v[0]); i++ {
		if c := v[0][i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			return nil
		}
	}
	return &v[0]
}

func apiAdvisor(ctx context.Context, rt *Runtime, to *db.Bot, dispatch bool, p auth.Principal) (bool, error) {
	if to == nil {
		return false, nil
	}
	if !dispatch {
		return to.Role != nil && *to.Role == "advisor", nil
	}
	var from *db.Bot
	if caller, ok := p.CallerBot(); ok {
		b, err := rt.anyBot(ctx, caller)
		if err != nil {
			return false, upstreamErr(err)
		}
		from = b
	}
	var project *db.Project
	if err := rt.Store.Read(func(q db.CoreConn) (err error) {
		project, err = db.ProjectByID(ctx, q, to.ProjectID)
		return err
	}); err != nil {
		return false, upstreamErr(err)
	}
	return project != nil && relaypolicy.APIBotConsultable(project, to, from), nil
}

func apiKindGate(ctx context.Context, rt *Runtime, to *db.Bot, p auth.Principal, b promptIn, attachments []string) error {
	if to == nil {
		return nil
	}
	if to.Kind == kinds.OpenAIAPI {
		if len(attachments) > 0 {
			return badValue(map[string]any{"error": "bad_request", "reason": "attachments_unsupported_for_kind", "kind": kinds.OpenAIAPI, "message": "openai-api 不支援附件", "sent": false})
		}
		text := strings.TrimSpace(*b.text)
		if text == "/compact" || strings.HasPrefix(text, "/compact ") {
			return badValue(map[string]any{"error": "compact_unsupported", "kind": kinds.OpenAIAPI, "message": "openai-api has no /compact command", "sent": false})
		}
	}
	if !kinds.IsAPI(to.Kind) {
		return nil
	}
	dispatch := p.Kind == auth.Bot || p.Kind == auth.Child || b.relayFrom != nil
	advisor, err := apiAdvisor(ctx, rt, to, dispatch, p)
	if err != nil {
		return err
	}
	if dispatch && !advisor {
		return forbiddenBody(map[string]any{"error": "member_not_dispatchable", "message": fmt.Sprintf("%s 是 %s（純 API 模型），只接受顧問請教，或母子模式下同專案頂層 bot 的請教（--expect-result）", to.Name, to.Kind), "sent": false})
	}
	if dispatch && advisor && !b.expectResult {
		return bad("api_native_prompt_unsupported: advisor requires expect_result")
	}
	if b.sendNow || b.clearDraft || b.submitDraft || b.shareReplyVisible || (dispatch && len(attachments) > 0) || b.ack || b.replyTo != nil {
		return bad("api_native_prompt_unsupported")
	}
	if !advisor && (b.startIfStopped || b.queueIfBusy) {
		return bad("api_native_prompt_unsupported")
	}
	return nil
}

func runPrompt(ctx context.Context, rt *Runtime, h http.Header, p auth.Principal, id string, b promptIn, attachments []string, quote *[2]string) (*promptReply, error) {
	to, err := rt.anyBot(ctx, id)
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: "bot_kind_unconfirmed"}
	}
	var kind *string
	if to != nil {
		kind = &to.Kind
	}
	if err := apiKindGate(ctx, rt, to, p, b, attachments); err != nil {
		return nil, err
	}
	user := p.Kind == auth.User
	if b.shareReplyVisible && !user {
		return nil, botUserOnly()
	}
	if (b.startIfStopped || b.sendNow) && !user {
		if p.Kind != auth.Bot {
			return nil, botUserOnly()
		}
		role, err := store.RoleOfBot(ctx, rt.Store, p.BotID)
		if err != nil {
			return nil, upstreamErr(err)
		}
		if role == nil {
			return nil, botUserOnly()
		}
	}
	var given *string
	if g := trimmed(b.crid); g != "" {
		v, err := validateRequestID("client_request_id", g)
		if err != nil {
			return nil, err
		}
		given = &v
	}
	crid := db.NewULID()
	if given != nil {
		crid = *given
	}
	if quote != nil && !user {
		return nil, refuseReply("reply_quote_user_only")
	}
	reply, err := resolveReply(ctx, rt, id, quote, *b.text, b.submitDraft, time.Now())
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(crid, relayReqPrefix) || strings.HasPrefix(crid, relayResultPrefx) || strings.HasPrefix(crid, withdrawnPrefix) {
		return nil, bad("client_request_id uses a reserved daemon prefix")
	}
	var rel *relayauth.Relay
	if user {
		err = refuseUserRelay(ctx, rt.Store, id, b.relayFrom)
	} else if p.Kind == auth.Child {
		child, e := rt.anyBot(ctx, p.ChildID)
		if e != nil {
			return nil, upstreamErr(e)
		}
		claim := trimmed(b.relayFrom)
		if child == nil || child.DeletedAt != nil || child.ManagedBy != "child" || child.ParentBotID == nil || *child.ParentBotID != p.ParentBotID || p.ChildID == agentrelay.DaemonSender || id != p.ParentBotID || p.ChildID == id || claim != "" && claim != p.ChildID {
			return nil, forbiddenBody(map[string]any{"error": "forbidden", "reason": "child_scope_denied"})
		}
		rel = &relayauth.Relay{From: p.ChildID}
	} else {
		claim := b.relayFrom
		if trimmed(claim) == "" {
			claim = visibleHeader(h, "X-AM-Bot-Id")
		}
		rel, err = relayauth.Authenticate(ctx, rt.Store, h, claim, id)
	}
	if err != nil {
		return nil, err
	}
	if !b.expectResult && rel != nil && p.Kind == auth.Bot {
		if to, _ := agyClaudeRedirect(ctx, rt, rel.From, id); to != "" {
			claude := "claude"
			id, kind = to, &claude
		}
	}
	var relayAuth *string
	if !b.expectResult && rel != nil {
		if relayAuth, err = relayBasis(ctx, rt, rel.From, id); err != nil {
			return nil, err
		}
	}
	if b.expectResult {
		return expectResult(ctx, rt, p, rel, id, kind, crid, b, attachments)
	}
	if rel != nil {
		v, err := rt.Intercept.Intercept(ctx, responder.Incoming{TargetBotID: id, FromBotID: rel.From, Text: *b.text, ClientRequestID: given, Attachments: attachments, Verified: true, Via: "api", Mark: responder.ReplyMark{Ack: b.ack, ReplyTo: b.replyTo}})
		if err != nil {
			return nil, err
		}
		if v != nil {
			return &promptReply{http.StatusAccepted, v}, nil
		}
	}
	ttl, err := parseCacheTTL(kind, b.cacheTTL)
	if err != nil {
		return nil, err
	}
	var from *string
	if rel != nil {
		from = &rel.From
	}
	src := prompt.TrustedRelay(from)
	src.Auth = relayAuth
	src.CacheTTL = ttl
	src.ReplyJSON = reply
	if (b.clearDraft || b.submitDraft) && rel != nil {
		return nil, bad("clear_draft / submit_draft are for the user's own prompts, not relayed ones")
	}
	var expect *string
	if b.clearDraft || b.submitDraft {
		if trimmed(b.draftToken) == "" {
			return nil, bad("clear_draft / submit_draft need expect_draft_token (the token the 409 showed)")
		}
		expect = b.draftToken
	}
	if rel != nil {
		if _, err := attach.Resolve(ctx, rt.Store, id, attachments); err != nil {
			return nil, bad(err.Error())
		}
		if err := ensureRelayMemberReady(ctx, rt, rel.From, id); err != nil {
			return nil, err
		}
	}
	var out ports.PromptOut
	switch {
	case b.submitDraft:
		if b.clearDraft || b.sendNow || b.startIfStopped || b.queueIfBusy || len(attachments) > 0 {
			return nil, bad("submit_draft sends the composer's draft as it is; it takes no other options")
		}
		out, err = rt.Drafts.SubmitComposerDraft(ctx, id, *expect, crid)
	case b.startIfStopped && !b.sendNow && !b.clearDraft:
		out, err = rt.Starting.PromptStartingOrQueue(ctx, id, *b.text, crid, attachments, src, b.queueIfBusy)
	case b.queueIfBusy && !b.clearDraft:
		out, err = rt.Prompt.PromptFromAPIQueueIfBusy(ctx, id, *b.text, crid, attachments, src, b.sendNow, expect)
	default:
		out, err = rt.Prompt.PromptFromAPI(ctx, id, *b.text, crid, attachments, src, b.sendNow, expect)
	}
	if err != nil {
		return nil, err
	}
	if b.shareReplyVisible {
		markShareReply(ctx, rt.Store, id, out.MessageID)
	}
	return ok200(out), nil
}

func relayBasis(ctx context.Context, rt *Runtime, from, to string) (*string, error) {
	basis, err := rt.Policy.PromptBasis(ctx, from, to, relay.AdmitNewRequest)
	if err != nil {
		return nil, policyErr(err)
	}
	return basis, nil
}

func clusterTarget(ctx context.Context, rt *Runtime, sender, id, name string) (*string, error) {
	from, err := rt.anyBot(ctx, sender)
	if err != nil {
		return nil, upstreamErr(err)
	}
	if from == nil {
		return nil, notFound("relay sender")
	}
	scope, err := rt.Cluster.SenderScope(ctx, *from)
	if err != nil {
		return nil, upstreamErr(err)
	}
	if scope == nil {
		return nil, forbiddenBody(map[string]any{"error": "forbidden", "reason": "cluster_manager_only"})
	}
	var key *string
	found := false
	if auto, isAuto := expertcluster.ParseAutoTarget(name); isAuto {
		members, err := rt.Cluster.ProjectExecutors(ctx, from.ProjectID)
		if err != nil {
			return nil, upstreamErr(err)
		}
		for _, m := range members {
			if m.ID == id && expertcluster.TierOf(m.Kind, m.TierModel()) == auto.Tier {
				found = true
				break
			}
		}
	} else {
		clusters, err := rt.Cluster.ProjectClusters(ctx, from.ProjectID)
		if err != nil {
			return nil, upstreamErr(err)
		}
	search:
		for _, c := range clusters {
			if c.Name != name {
				continue
			}
			for _, m := range c.Members {
				if m.ID == id {
					s, err := expertcluster.KeyFromCluster(from.ProjectID, c).JSON()
					if err != nil {
						return nil, upstreamErr(err)
					}
					key, found = &s, true
					break search
				}
			}
		}
	}
	if !found {
		return nil, bad("target is not a member of that cluster")
	}
	if !scope.Allows(id) {
		return nil, forbiddenBody(map[string]any{"error": "forbidden", "reason": "cluster_not_dispatchable"})
	}
	return key, nil
}

type AgyClaudeFallbacks interface {
	AgyClaudeFallback(ctx context.Context, targetID string) (*expertcluster.ClaudeFallback, error)
}

func agyClaudeRedirect(ctx context.Context, rt *Runtime, sender, id string) (to string, note map[string]any) {
	fb, ok := rt.Cluster.(AgyClaudeFallbacks)
	if !ok {
		return "", nil
	}
	got, err := fb.AgyClaudeFallback(ctx, id)
	if err != nil {
		slog.Warn("could not check the agy Claude fallback; keeping the original target", "target", id, "error", err)
		return "", nil
	}
	if got == nil {
		return "", nil
	}
	if got.To != "" {
		if _, err := rt.Policy.PromptBasis(ctx, sender, got.To, relay.AdmitNewRequest); err == nil {
			slog.Info("agy Claude quota exhausted; redirecting the request to a cc0 claude bot", "from", id, "to", got.To)
			return got.To, map[string]any{"redirected_from": id, "redirected_to": got.To, "fallback_reason": got.Reason}
		}
		got.Reason += "; the sender may not dispatch to the fallback bot, left on the original target"
	}
	slog.Warn("agy Claude quota exhausted; no cc0 fallback", "target", id, "reason", got.Reason)
	return "", map[string]any{"fallback_reason": got.Reason}
}

func expectResult(ctx context.Context, rt *Runtime, p auth.Principal, rel *relayauth.Relay, id string, kind *string, crid string, b promptIn, attachments []string) (reply *promptReply, err error) {
	var note map[string]any
	defer func() {
		if body, ok := replyBody(reply); ok {
			for k, v := range note {
				body[k] = v
			}
		}
	}()
	sender, ok := p.CallerBot()
	if !ok {
		return nil, bad("expect_result requires a bot principal")
	}
	if rel == nil || rel.From != sender {
		return nil, bad("expect_result requires authenticated relay")
	}
	if strings.TrimSpace(*b.text) == "" {
		return nil, bad("text must not be empty")
	}
	if b.sendNow || b.startIfStopped || b.clearDraft || b.submitDraft || b.ack || b.replyTo != nil {
		return nil, bad("expect_result cannot be combined with interruption, startup, drafts or acknowledgement")
	}
	files, err := expectreq.Files(attachments)
	if err != nil {
		return nil, upstreamErr(err)
	}
	var cluster *string
	if c := trimmed(b.cluster); c != "" {
		cluster = &c
	}
	req := expectreq.Request{Sender: sender, Target: id, CRID: crid, Text: *b.text, Attachments: attachments, Track: b.track, Cluster: cluster}
	existing, err := rt.Requests.Existing(ctx, req)
	if err != nil {
		return nil, upstreamErr(err)
	}
	if existing != nil {
		if existing.Text != *b.text || existing.Files != files {
			return nil, expectreq.Reused()
		}
		return stateReply(existing.ID, existing.Turn, existing.State), nil
	}
	if to, n := agyClaudeRedirect(ctx, rt, sender, id); n != nil {
		note = n
		if to != "" {
			orig, claude := id, "claude"
			id, kind, cluster = to, &claude, nil
			req.Target, req.Cluster, req.RedirectedFrom = to, nil, &orig
		}
	}
	basis, err := relayBasis(ctx, rt, sender, id)
	if err != nil {
		return nil, err
	}
	if cluster != nil {
		if req.ClusterKey, err = clusterTarget(ctx, rt, sender, id, *cluster); err != nil {
			return nil, err
		}
	}
	if _, err := attach.Resolve(ctx, rt.Store, id, attachments); err != nil {
		return nil, bad(err.Error())
	}
	api := kind != nil && kinds.IsAPI(*kind)
	if !api {
		if err := ensureRelayMemberReady(ctx, rt, sender, id); err != nil {
			return nil, err
		}
	}
	created, err := rt.Requests.Create(ctx, req)
	if err != nil {
		return nil, err
	}
	defer created.Unlock()
	rid := created.ID
	if !created.Inserted || created.State != "pending" || created.Turn != nil {
		return stateReply(rid, created.Turn, created.State), nil
	}
	if cluster != nil && !rt.Claims.MemberIdle(ctx, id) {
		return pending(rid, map[string]any{"cluster": *cluster}), nil
	}
	if req.ClusterKey != nil {
		got, err := rt.Claims.ClaimTarget(ctx, rid, id, *cluster)
		if errors.Is(err, ports.ErrClaimCollision) {
			return pending(rid, map[string]any{"cluster": *cluster}), nil
		}
		if err != nil {
			return nil, upstreamErr(err)
		}
		if got == nil || *got != id {
			return pending(rid, map[string]any{"cluster": *cluster}), nil
		}
	}
	key := relayReqPrefix + rid
	var out ports.PromptOut
	if api {
		var stop *promptReply
		if out, stop, err = deliverAPI(ctx, rt, rid, id, *kind, key, b, attachments); err != nil || stop != nil {
			return stop, err
		}
	} else {
		src := prompt.TrustedRelay(&sender)
		src.Auth = basis
		out, err = rt.Prompt.PromptFromAPIQueueIfBusy(ctx, id, *b.text, key, attachments, src, false, nil)
		if err != nil {
			slog.Warn("relay request accepted for later reconciliation", "request", rid, "error", err)
			permanent := false
			var lc *ports.LcError
			if errors.As(err, &lc) {
				switch lc.Kind {
				case ports.LcBad, ports.LcBadValue, ports.LcNotFound, ports.LcForbidden:
					permanent = true
				case ports.LcNotFoundValue, ports.LcConflict, ports.LcUnprocessable, ports.LcUnavailable, ports.LcUncommitted, ports.LcUpstream:
				}
			}
			if cluster != nil && lc != nil && lc.Kind == ports.LcConflict {
				rt.Claims.SkipRefused(rid, id)
			}
			if permanent {
				if permanent, err = rt.Requests.FailUndelivered(ctx, rid, key); err != nil {
					return nil, upstreamErr(err)
				}
			}
			delivery := "pending"
			if permanent {
				delivery = "failed"
			}
			return requestReply(http.StatusAccepted, rid, nil, delivery, nil), nil
		}
	}
	updated, err := rt.Requests.AttachTurn(ctx, rid, string(out.TurnID))
	if err != nil {
		return nil, upstreamErr(err)
	}
	if !updated {
		state, turn, err := rt.Requests.State(ctx, rid)
		if err != nil {
			return nil, upstreamErr(err)
		}
		return stateReply(rid, turn, state), nil
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, upstreamErr(err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, upstreamErr(err)
	}
	body["request_id"] = rid
	return ok200(body), nil
}

func replyBody(r *promptReply) (map[string]any, bool) {
	if r == nil {
		return nil, false
	}
	m, ok := r.body.(map[string]any)
	return m, ok
}

func deliverAPI(ctx context.Context, rt *Runtime, rid, id, kind, key string, b promptIn, attachments []string) (ports.PromptOut, *promptReply, error) {
	var none ports.PromptOut
	reached, capUSD, spentUSD, err := rt.APICap.TotalCapReached(relay.CapWaitContext(ctx), kind)
	if err != nil {
		if markErr := relay.CapUnreadable(ctx, rt.Store, rid); markErr != nil {
			slog.Warn("could not record unreadable API spending cap", "request", rid)
		}
		return none, pending(rid, nil), nil
	}
	if reached {
		reason := "api_total_cap_reached:cap=" + capUSD + ":spent=" + spentUSD
		if err := rt.Requests.Fail(ctx, rid, reason); err != nil {
			return none, nil, upstreamErr(err)
		}
		return none, failed(rid, reason), nil
	}
	run, err := rt.activeRun(ctx, id)
	if err != nil {
		return none, nil, upstreamErr(err)
	}
	if run == nil || run.State != "running" {
		if run != nil && run.State == "starting" {
			return none, pending(rid, nil), nil
		}
		failure, err := rt.APIStart.NativeStart(ctx, id)
		if err != nil {
			return none, nil, upstreamErr(err)
		}
		if failure == nil {
			return none, pending(rid, nil), nil
		}
		if err := rt.Requests.Fail(ctx, rid, *failure); err != nil {
			return none, nil, upstreamErr(err)
		}
		return none, failed(rid, *failure), nil
	}
	inflight, err := rt.Requests.APIInFlight(ctx, id)
	if err != nil {
		return none, nil, upstreamErr(err)
	}
	if inflight {
		return none, pending(rid, nil), nil
	}
	ttl, err := parseCacheTTL(&kind, b.cacheTTL)
	if err != nil {
		return none, nil, err
	}
	secs := int64(300)
	if ttl != nil {
		secs = *ttl
	}
	out, err := rt.APIPrompt.APINativePromptTTL(ctx, id, *b.text, key, secs, attachments, nil)
	if err != nil {
		slog.Warn("claude-api relay prompt unconfirmed, keeping pending for reconciliation", "request", rid, "error", err)
		return none, pending(rid, nil), nil
	}
	return out, nil, nil
}
