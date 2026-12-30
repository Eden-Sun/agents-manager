package relay

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/spawnhints"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	herdrProbeTimeout   = 3 * time.Second
	ExpertNoChild       = "專家模式沒有 child：用 agm peers 找同專案的頂層執行者／顧問，以 herdr agent prompt bot:<id> --expect-result 派工；管理者缺人手用 agm hire 增聘執行者。"
	sqlSpawnProject     = "SELECT deleted_at IS NOT NULL, mode FROM projects WHERE id=?"
	childCredentialSecs = 900
)

type PaneInfo struct {
	Agent, ForegroundCwd, Cwd *string
}

type SpawnHerdr interface {
	PaneGet(ctx context.Context, pane string) (*PaneInfo, error)
	AgentList(ctx context.Context) ([]ChildAgent, error)
}

type SpawnFence interface {
	AuthorityKey() string
	IsCurrentNow() bool
	RunCurrent(ctx context.Context, fn func(context.Context) error) (error, bool)
	SessionForBot(ctx context.Context, botID string) *string
	Herdr(ctx context.Context, session string) SpawnHerdr
}

type SpawnHosts interface {
	Fence(ctx context.Context, host string) SpawnFence
}

type SpawnRoles interface {
	SpawnAuthority(ctx context.Context, botID string) error
}

type Identity struct{ Name, Kind string }

type SpawnSupport interface {
	IdentitiesForHost(ctx context.Context, host string) []Identity
	CachedModels(ctx context.Context, host, kind string, identity *string) (any, bool)
	PretrustForStart(ctx context.Context, parentID, kind string, identity *string, host, cwd string) []string
	NotePurpose(ctx context.Context, host, pane, botID, purpose string) error
	ClaimForRun(ctx context.Context, botID, parentRun, pane string) error
	ScheduleDeferredPass(host string)
	RequestImmediatePass(host string)
}

type SpawnResult struct {
	Status int
	Body   map[string]any
}

func fail(status int, reason, message string) SpawnResult {
	return SpawnResult{Status: status, Body: map[string]any{"error": message, "reason": reason}}
}

func ok(body map[string]any) SpawnResult { return SpawnResult{Status: http.StatusOK, Body: body} }

func (d *Deps) spawnReady() *SpawnResult {
	if d.ready() != nil || d.Gate == nil {
		r := fail(http.StatusServiceUnavailable, "spawn_unavailable", "spawn gate unavailable; spawn refused")
		return &r
	}
	return nil
}

func (d *Deps) authenticatedBot(ctx context.Context, botID, token string) (*spawnBot, *SpawnResult) {
	b, err := d.loadSpawnBot(ctx, botID)
	if err != nil {
		slog.Warn("credential spawn could not read bot proof", "bot", botID, "error", err)
		r := fail(http.StatusServiceUnavailable, "bot_unreadable", "bot credential could not be checked; spawn refused")
		return nil, &r
	}
	if b == nil || b.DeletedAt != nil || token == "" || !agentrelay.CtEq(token, b.HookToken) {
		r := fail(http.StatusUnauthorized, "bad_bot_proof", "unknown bot or bad token")
		return nil, &r
	}
	if d.refusesBotPrincipal(ctx, b.ID) {
		r := fail(http.StatusForbidden, "restricted_bot", "a restricted share bot cannot spawn panes")
		return nil, &r
	}
	return b, nil
}

func hasHeader(h http.Header, name string) bool { return len(h.Values(name)) > 0 }

func (d *Deps) spawnActor(ctx context.Context, h http.Header, claimed string) (*spawnBot, bool, *SpawnResult) {
	if !hasHeader(h, "X-AM-Child-Spawn-Id") && !hasHeader(h, "X-AM-Child-Token") {
		b, r := d.authenticatedBot(ctx, claimed, h.Get("X-AM-Bot-Token"))
		return b, false, r
	}
	for _, n := range []string{"X-AM-Bot-Id", "X-AM-Bot-Token", "X-AM-Token", "X-AM-Service-Id", "X-AM-Service-Token"} {
		if hasHeader(h, n) {
			r := fail(http.StatusUnauthorized, "mixed_proof", "mixed credentials")
			return nil, true, &r
		}
	}
	p, status := d.AuthenticateChild(ctx, h.Get("X-AM-Child-Spawn-Id"), h.Get("X-AM-Child-Token"))
	if p == nil {
		r := fail(status, "bad_child_proof", "child credential unavailable or invalid")
		return nil, true, &r
	}
	if claimed != p.ParentID && claimed != p.ChildID {
		r := fail(http.StatusForbidden, "child_scope_denied", "child identity mismatch")
		return nil, true, &r
	}
	b, err := d.loadSpawnBot(ctx, p.ChildID)
	if err != nil {
		r := fail(http.StatusServiceUnavailable, "bot_unreadable", "child unavailable")
		return nil, true, &r
	}
	if b == nil || b.DeletedAt != nil {
		r := fail(http.StatusUnauthorized, "bad_child_proof", "child unavailable")
		return nil, true, &r
	}
	if d.refusesBotPrincipal(ctx, b.ID) {
		r := fail(http.StatusForbidden, "restricted_bot", "a restricted share bot cannot spawn panes")
		return nil, true, &r
	}
	return b, true, nil
}

func (d *Deps) roleAllows(ctx context.Context, bot string) bool {
	return d.Roles != nil && d.Roles.SpawnAuthority(ctx, bot) == nil
}

func (d *Deps) childPretrustIdentity(ctx context.Context, parent *spawnBot, host, kind, requested string) *string {
	var inherited *string
	if parent.Kind == kind && parent.Identity != nil {
		if v := strings.TrimSpace(*parent.Identity); v != "" {
			inherited = &v
		}
	}
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return inherited
	}
	if d.Support != nil {
		for _, i := range d.Support.IdentitiesForHost(ctx, host) {
			if i.Name == requested && i.Kind == kind {
				return &requested
			}
		}
	}
	slog.Warn("spawn begin named an identity this host does not have for that kind; pre-trusting with the inherited one", "parent", parent.Name, "host", host, "child_kind", kind, "identity", requested)
	return inherited
}

func validChildName(name string) bool {
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(isASCIIAlnum(rune(c)) || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func sameRun(r *db.Run, id *string) bool {
	if r == nil || id == nil {
		return r == nil && id == nil
	}
	return r.ID == *id
}

type SpawnBegin struct {
	BotID, TimeoutMs, Purpose, PaneID, ChildName, Kind, Identity, Model string
}

func (d *Deps) SpawnBegin(ctx context.Context, h http.Header, body SpawnBegin) SpawnResult {
	if r := d.spawnReady(); r != nil {
		return *r
	}
	bot, isChild, r := d.spawnActor(ctx, h, body.BotID)
	if r != nil {
		return *r
	}
	if isChild && body.Purpose != "pane" {
		return fail(http.StatusForbidden, "child_scope_denied", "children cannot spawn agents")
	}
	body.BotID = bot.ID
	var deleted bool
	var mode string
	var found bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		found, err = scanOne(ctx, q, sqlSpawnProject, []any{bot.ProjectID}, &deleted, &mode)
		return err
	}); err != nil || !found || deleted {
		return fail(http.StatusForbidden, "project_unavailable", "project unavailable; spawn refused")
	}
	if mode == "expert" && body.Purpose != "pane" && !d.roleAllows(ctx, bot.ID) {
		return fail(http.StatusForbidden, "expert_no_child", ExpertNoChild)
	}
	if r := d.metaSpawnRefusal(ctx, bot, body); r != nil {
		return *r
	}
	host, err := d.botHost(ctx, bot.ID)
	if err != nil {
		slog.Warn("credential spawn could not read bot host", "bot", bot.ID, "error", err)
		return fail(http.StatusServiceUnavailable, "host_unreadable", "bot host could not be checked; spawn refused")
	}
	var fence SpawnFence
	if d.Hosts != nil {
		fence = d.Hosts.Fence(ctx, host)
	}
	if fence == nil {
		return fail(http.StatusConflict, "spawn_host_unavailable", "bot host is unavailable; spawn refused")
	}
	var childIdentity **string
	var resolved *string
	if body.Purpose == "agent" && muse.ForbiddenMetaModel(body.Kind, body.Model) {
		return fail(http.StatusBadRequest, "meta_model_forbidden", muse.ForbiddenMetaMessage(body.Kind, body.Model))
	}
	if body.Purpose == "agent" && body.Kind == muse.Kind && d.Quotas != nil {
		ci := d.childPretrustIdentity(ctx, bot, host, body.Kind, body.Identity)
		ident := ci
		if bot.Kind == body.Kind && strings.TrimSpace(body.Identity) == "" {
			if run, rerr := d.activeRun(ctx, bot.ID); rerr == nil && run != nil && run.RuntimeIdentity != nil {
				if v := strings.TrimSpace(*run.RuntimeIdentity); v != "" {
					ident = &v
				} else {
					ident = nil
				}
			}
		}
		if ident != nil && tools.IsBuiltinDefaultIdentity(body.Kind, *ident) {
			ident = nil
		}
		if plan, ok := d.Quotas.PlanForAccount(d.Identities, host, body.Kind, ident); ok {
			if strings.TrimSpace(body.Model) != "" {
				if !muse.PlanAllowsModel(plan, body.Model) {
					return fail(http.StatusBadRequest, "meta_model_forbidden", muse.PlanBlockedMessage(plan, body.Model))
				}
			} else if muse.RestrictedPlan(plan) && d.Support != nil {
				if snap, found := d.Support.CachedModels(ctx, host, body.Kind, ident); found {
					if def := muse.DefaultModelOf(snap); def != "" && !muse.PlanAllowsModel(plan, def) {
						return fail(http.StatusBadRequest, "meta_model_forbidden", muse.PlanBlockedDefaultMessage(plan, def))
					}
				}
			}
		}
	}
	if body.Purpose == "agent" && body.Kind == muse.Kind && bot.Model != nil && muse.IsAPIModel(*bot.Model) && muse.IsAPIModel(body.Model) {
		real := muse.APIModelRealID
		resolved = &real
	}
	if body.Purpose == "agent" && body.Kind == kinds.MuseClaude && bot.Model != nil && muse.IsMetaClaudeBot(bot.Kind, *bot.Model) && muse.IsClaudeAPIModel(body.Model) {
		real, _ := muse.ResolveClaudeAPIModel(body.Model)
		resolved = &real
	}
	if body.Purpose == "agent" && body.Kind == "codex" && strings.TrimSpace(body.Model) != "" {
		ci := d.childPretrustIdentity(ctx, bot, host, body.Kind, body.Identity)
		childIdentity = &ci
		ident := ci
		if ident != nil && tools.IsBuiltinDefaultIdentity(body.Kind, *ident) {
			ident = nil
		}
		if d.Support != nil {
			if snap, ok := d.Support.CachedModels(ctx, host, body.Kind, ident); ok {
				m, err := ResolveSpawnModel(snap, strings.TrimSpace(body.Model))
				if err != nil {
					return fail(http.StatusUnprocessableEntity, "previous_model_generation", err.Error())
				}
				resolved = m
			}
		}
	}
	run, err := d.activeRun(ctx, bot.ID)
	if err != nil {
		slog.Warn("credential spawn could not read active run", "bot", bot.ID, "error", err)
		return fail(http.StatusServiceUnavailable, "run_unreadable", "active run could not be checked; spawn refused")
	}
	var session *string
	if run != nil && nonEmpty(run.HerdrSession) {
		session = run.HerdrSession
	} else {
		session = fence.SessionForBot(ctx, bot.ID)
	}
	if session == nil {
		return fail(http.StatusConflict, "spawn_session_unavailable", "bot session is unavailable; spawn refused")
	}
	authority := SpawnAuthority{Host: host, HostAuthority: fence.AuthorityKey(), HerdrSession: *session}
	if run != nil {
		id := run.ID
		authority.RunID = &id
	}
	permitID := db.NewULID()
	if err := d.Gate.Reserve(body.BotID, permitID, PermitTTLFor(body.TimeoutMs), &authority); err != nil {
		if errors.Is(err, ErrPermitCap) {
			return fail(http.StatusConflict, "spawn_permit_cap", "too many spawns in flight for this bot; retry later")
		}
		return fail(http.StatusConflict, "credential_rotation_pending", "credential rotation is checking child panes; spawn refused")
	}
	release := func(res SpawnResult) SpawnResult {
		d.Gate.Release(body.BotID, permitID)
		return res
	}
	if _, _, r := d.spawnActor(ctx, h, body.BotID); r != nil {
		return release(*r)
	}
	current, err := d.activeRun(ctx, bot.ID)
	runIsCurrent := err == nil && sameRun(current, authority.RunID)
	if err != nil {
		slog.Warn("credential spawn could not recheck active run", "bot", bot.ID, "error", err)
	}
	h2, herr := d.botHost(ctx, bot.ID)
	if !fence.IsCurrentNow() || herr != nil || h2 != authority.Host || !runIsCurrent {
		return release(fail(http.StatusConflict, "spawn_authority_changed", "bot host or run changed while reserving spawn; retry"))
	}
	resp := map[string]any{"permit_id": permitID}
	if resolved != nil {
		resp["resolved_model"] = *resolved
	}
	if body.Purpose != "agent" || body.PaneID == "" || body.ChildName == "" {
		return ok(resp)
	}
	client := fence.Herdr(ctx, authority.HerdrSession)
	if client == nil {
		return release(fail(http.StatusServiceUnavailable, "spawn_session_unavailable", "cannot verify child pane"))
	}
	pctx, cancel := context.WithTimeout(ctx, herdrProbeTimeout)
	pane, perr := client.PaneGet(pctx, body.PaneID)
	var agents []ChildAgent
	var aerr error
	if perr == nil {
		agents, aerr = client.AgentList(pctx)
	}
	cancel()
	emptyPane := perr == nil && aerr == nil && pane != nil && !nonEmpty(pane.Agent)
	for _, a := range agents {
		if a.PaneID == body.PaneID {
			emptyPane = false
		}
	}
	if !emptyPane || !fence.IsCurrentNow() {
		return release(fail(http.StatusConflict, "spawn_pane_unverified", "child pane is missing, occupied, or cannot be verified"))
	}
	cur, cerr := d.activeRun(ctx, bot.ID)
	if cerr != nil {
		cur = nil
	}
	if !d.roleAllows(ctx, bot.ID) || !sameRun(cur, authority.RunID) || !fence.IsCurrentNow() {
		return release(fail(http.StatusForbidden, "spawn_authority_changed", "spawn authorization changed during pane verification"))
	}
	if !validChildName(body.ChildName) {
		return release(fail(http.StatusBadRequest, "invalid_child_name", "child name contains invalid characters"))
	}
	switch kinds.Harness(body.Kind) {
	case "agy", "claude", "codex", "grok":
		cwd := ""
		if pane.ForegroundCwd != nil {
			cwd = strings.TrimSpace(*pane.ForegroundCwd)
		} else if pane.Cwd != nil {
			cwd = strings.TrimSpace(*pane.Cwd)
		}
		if cwd == "" {
			slog.Warn("child pane has no cwd; cannot pre-trust child workspace", "parent", bot.Name, "host", authority.Host, "pane", body.PaneID)
			break
		}
		var ident *string
		if childIdentity != nil {
			ident = *childIdentity
		} else {
			ident = d.childPretrustIdentity(ctx, bot, authority.Host, body.Kind, body.Identity)
		}
		if d.Support == nil {
			slog.Warn("could not pre-trust child workspace", "parent", bot.Name, "host", authority.Host, "target_cwd", cwd, "warning", "pretrust not wired")
			break
		}
		for _, w := range d.Support.PretrustForStart(ctx, bot.ID, body.Kind, ident, authority.Host, cwd) {
			slog.Warn("could not pre-trust child workspace", "parent", bot.Name, "host", authority.Host, "target_cwd", cwd, "warning", w)
		}
	}
	spawnID := db.NewULID()
	token := store.NewToken()
	if err := d.exec(ctx, sqlIssueCredential, spawnID, HashChildToken(token), bot.ID, body.ChildName, authority.Host, authority.HerdrSession, body.PaneID, db.Now(), db.IsoIn(childCredentialSecs)); err != nil {
		slog.Warn("cannot issue child credential", "error", err)
		return release(fail(http.StatusServiceUnavailable, "child_credential_unavailable", "cannot issue child credential"))
	}
	resp["spawn_id"] = spawnID
	resp["child_token"] = token
	return ok(resp)
}

type SpawnClaim struct{ BotID, ParentRunID, PaneID string }

func (d *Deps) SpawnClaim(ctx context.Context, h http.Header, body SpawnClaim) SpawnResult {
	if d.ready() != nil {
		return fail(http.StatusServiceUnavailable, "spawn_unavailable", "spawn claim unavailable")
	}
	bot, r := d.authenticatedBot(ctx, body.BotID, h.Get("X-AM-Bot-Token"))
	if r != nil {
		return *r
	}
	pane := strings.TrimSpace(body.PaneID)
	if pane == "" {
		return fail(http.StatusBadRequest, "pane_id_missing", "herdr did not identify the started pane")
	}
	if d.Support == nil {
		return fail(http.StatusServiceUnavailable, "claim_unrecorded", "spawn claim could not be recorded")
	}
	if err := d.Support.ClaimForRun(ctx, bot.ID, body.ParentRunID, pane); err != nil {
		if errors.Is(err, spawnhints.ErrPaneHeld) {
			return fail(http.StatusConflict, "pane_claimed", "pane is held by another live bot")
		}
		slog.Warn("spawn claim could not be recorded", "bot", bot.ID, "pane", pane, "error", err)
		return fail(http.StatusServiceUnavailable, "claim_unrecorded", "spawn claim could not be recorded")
	}
	if host, err := d.botHost(ctx, bot.ID); err == nil {
		d.Support.ScheduleDeferredPass(host)
	}
	return ok(map[string]any{"pane_id": pane, "claimed": true})
}

type SpawnFinish struct{ BotID, PermitID, PaneID, Purpose string }

type spawnErr struct {
	status          int
	reason, message string
}

func (e *spawnErr) Error() string { return e.reason }

func (d *Deps) SpawnFinish(ctx context.Context, h http.Header, body SpawnFinish) SpawnResult {
	if r := d.spawnReady(); r != nil {
		return *r
	}
	bot, _, r := d.spawnActor(ctx, h, body.BotID)
	if r != nil {
		return *r
	}
	body.BotID = bot.ID
	pane := strings.TrimSpace(body.PaneID)
	if pane == "" {
		return fail(http.StatusBadRequest, "pane_id_missing", "herdr did not identify the created pane; spawn remains fenced")
	}
	claim, err := beginFinishClaim(d.Gate, body.BotID, body.PermitID, pane)
	switch err {
	case nil:
	case ErrFinishPaneMismatch:
		return fail(http.StatusConflict, "spawn_permit_mismatch", "spawn permit is already bound to another pane")
	case ErrFinishInProgress:
		return fail(http.StatusConflict, "spawn_finish_in_progress", "spawn permit is already being finished")
	default:
		return fail(http.StatusConflict, "spawn_permit_missing", "spawn permit is missing; rotation safety is unknown")
	}
	defer claim.close()
	authority := claim.authority
	if authority == nil {
		claim.reject()
		return fail(http.StatusConflict, "spawn_authority_missing", "spawn permit has no captured authority; retry spawn")
	}
	currentHost, err := d.botHost(ctx, bot.ID)
	if err != nil {
		slog.Warn("credential spawn could not read bot host", "bot", bot.ID, "error", err)
		return fail(http.StatusServiceUnavailable, "host_unreadable", "bot host could not be checked; spawn remains fenced")
	}
	var fence SpawnFence
	if d.Hosts != nil {
		fence = d.Hosts.Fence(ctx, authority.Host)
	}
	if fence == nil || fence.AuthorityKey() != authority.HostAuthority || currentHost != authority.Host {
		claim.reject()
		return fail(http.StatusConflict, "spawn_host_superseded", "spawn host changed after the permit was issued")
	}
	run, err := d.activeRun(ctx, bot.ID)
	if err != nil {
		slog.Warn("credential spawn could not read active pane", "bot", bot.ID, "error", err)
		return fail(http.StatusServiceUnavailable, "run_unreadable", "parent pane could not be checked; spawn remains fenced")
	}
	if !sameRun(run, authority.RunID) {
		claim.reject()
		return fail(http.StatusConflict, "spawn_run_superseded", "bot run changed after the permit was issued")
	}
	session := fence.SessionForBot(ctx, bot.ID)
	if run != nil && nonEmpty(run.HerdrSession) {
		session = run.HerdrSession
	}
	if session == nil || *session != authority.HerdrSession {
		claim.reject()
		return fail(http.StatusConflict, "spawn_session_superseded", "bot session changed after the permit was issued")
	}
	client := fence.Herdr(ctx, authority.HerdrSession)
	if client == nil {
		claim.reject()
		return fail(http.StatusConflict, "spawn_host_superseded", "spawn host session is no longer available")
	}
	var parentPane *string
	if run != nil {
		parentPane = run.PaneID
	}
	opErr, current := fence.RunCurrent(ctx, func(ctx context.Context) error {
		host, err := d.botHost(ctx, bot.ID)
		if err != nil {
			slog.Warn("credential spawn could not recheck bot host", "bot", bot.ID, "error", err)
			return &spawnErr{http.StatusServiceUnavailable, "host_unreadable", "bot host could not be rechecked; spawn remains fenced"}
		}
		cur, err := d.activeRun(ctx, bot.ID)
		if err != nil {
			slog.Warn("credential spawn could not recheck active run", "bot", bot.ID, "error", err)
			return &spawnErr{http.StatusServiceUnavailable, "run_unreadable", "active run could not be rechecked; spawn remains fenced"}
		}
		if host != authority.Host || !sameRun(cur, authority.RunID) {
			return &spawnErr{http.StatusConflict, "spawn_authority_changed", "bot host or run changed before pane registration"}
		}
		p, err := client.PaneGet(ctx, pane)
		if err != nil {
			slog.Warn("credential spawn could not verify pane", "bot", bot.ID, "pane", pane, "error", err)
			return &spawnErr{http.StatusServiceUnavailable, "spawn_pane_unreadable", "created pane could not be verified; spawn remains fenced"}
		}
		if p == nil {
			return &spawnErr{http.StatusServiceUnavailable, "spawn_pane_unverified", "created pane was not found in the captured herdr session; retry finish"}
		}
		if parentPane != nil && *parentPane == pane {
			return nil
		}
		if d.Support == nil {
			return &spawnErr{http.StatusServiceUnavailable, "pane_registration_failed", "created pane could not be registered; spawn remains fenced"}
		}
		if err := d.Support.NotePurpose(ctx, authority.Host, pane, bot.ID, strings.TrimSpace(body.Purpose)); err != nil {
			slog.Warn("credential-bearing pane could not be registered", "bot", bot.ID, "pane", pane, "error", err)
			return &spawnErr{http.StatusServiceUnavailable, "pane_registration_failed", "created pane could not be registered; spawn remains fenced"}
		}
		return nil
	})
	if !current {
		opErr = &spawnErr{http.StatusConflict, "spawn_host_superseded", "spawn host changed before pane registration"}
	}
	if opErr != nil {
		se, isSpawn := opErr.(*spawnErr)
		if !isSpawn {
			se = &spawnErr{http.StatusServiceUnavailable, "pane_registration_failed", "created pane could not be registered; spawn remains fenced"}
		}
		if se.status == http.StatusConflict {
			claim.reject()
		}
		return fail(se.status, se.reason, se.message)
	}
	if !claim.complete() {
		return fail(http.StatusConflict, "spawn_permit_missing", "spawn permit changed while registering the pane")
	}
	return ok(map[string]any{"pane_id": pane, "registered": true})
}

type SpawnAbort struct{ BotID, PermitID string }

func (d *Deps) SpawnAbort(ctx context.Context, h http.Header, body SpawnAbort) SpawnResult {
	if r := d.spawnReady(); r != nil {
		return *r
	}
	bot, _, r := d.spawnActor(ctx, h, body.BotID)
	if r != nil {
		return *r
	}
	return ok(map[string]any{"released": d.Gate.Release(bot.ID, body.PermitID)})
}
