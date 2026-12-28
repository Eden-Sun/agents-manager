package deploy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploywait"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploywhatsnew"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/swapwindow"
)

const (
	Group = "deploy"

	RouteStatus        = "/api/deploy/status"
	RouteWhatsNew      = "/api/deploy/whats-new"
	RouteNow           = "/api/deploy/now"
	RouteEscalate      = "/api/deploy/wait/escalate"
	RouteDismiss       = "/api/deploy/wait/dismiss"
	RouteProbe         = "/api/services/daemon-swap/probe/{id}"
	RouteRestartWindow = "/api/services/daemon-swap/restart-window"

	daemonSwap     = "daemon-swap"
	probeText      = "[build 自測，回 ok 即可，不要做任何事]"
	defaultTTLSecs = int64(900)
	botDeletedSQL  = "SELECT deleted_at FROM bots WHERE id = ?"
)

var errUnreadableBody = errors.New("deploy: request body could not be read")

type nowIn struct {
	_   struct{} `serde:"NowIn"`
	SHA *string  `json:"sha" serde:"default"`
}

type actIn struct {
	_  struct{} `serde:"ActIn"`
	ID string   `json:"id"`
}

type escalateIn struct {
	_             struct{} `serde:"EscalateIn"`
	ID            string   `json:"id"`
	InterruptCall bool     `json:"interrupt_call" serde:"default"`
}

type swapWindowIn struct {
	_         struct{} `serde:"SwapWindowIn,deny_unknown_fields"`
	Owner     string   `json:"owner"`
	Commit    string   `json:"commit"`
	TTLSecs   *int64   `json:"ttl_secs" serde:"default"`
	Preflight bool     `json:"preflight" serde:"default"`
}

type rejected struct{ axumjson.Rejection }

func (r *rejected) Error() string { return r.Message }

func decoded(rej axumjson.Rejection, err error) error {
	if err != nil {
		slog.Debug("deploy request body could not be read", "error", err)
		return errUnreadableBody
	}
	if rej.Status != 0 {
		return &rejected{rej}
	}
	return nil
}

type Prompter interface {
	PromptFromAPI(ctx context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error)
}

type Runtime struct {
	Store          *db.CoreStore
	Now            *deploynow.Service
	Wait           *deploywait.Service
	WhatsNew       *deploywhatsnew.Service
	Acquire        func(ctx context.Context, req maint.AcquireRequest) (map[string]any, error)
	Safety         func(ctx context.Context, approvalID, owner string) (map[string]any, error)
	Prompt         Prompter
	RunningSHAFull string
	Unwired        func(route string) []string
}

func (rt *Runtime) problem(route string) []string {
	var out []string
	check := func(name string, absent bool) {
		if absent {
			out = append(out, name)
		}
	}
	check("Store", rt.Store == nil)
	check("Now", rt.Now == nil)
	check("Wait", rt.Wait == nil)
	if route == RouteWhatsNew {
		check("WhatsNew", rt.WhatsNew == nil)
	}
	check("Acquire", rt.Acquire == nil)
	if route == RouteRestartWindow {
		check("Safety", rt.Safety == nil)
	}
	check("Prompt", rt.Prompt == nil)
	if rt.Unwired != nil {
		out = append(out, rt.Unwired(route)...)
	}
	return out
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) { current.Store(&rt) }

func Reset() { current.Store(nil) }

type handlerFunc func(rt *Runtime, p auth.Principal, r *http.Request) (any, error)

func init() {
	deps.RouteGroup(RouteStatus, Group, deps.UserAndBot, serve(RouteStatus, getStatus))
	deps.RouteGroup(RouteWhatsNew, Group, deps.UserAndBot, serve(RouteWhatsNew, getWhatsNew))
	deps.RouteWrite(http.MethodPost, RouteNow, Group, deps.UserAndBot, serve(RouteNow, postNow))
	deps.RouteWrite(http.MethodPost, RouteEscalate, Group, deps.UserAndBot, serve(RouteEscalate, postEscalate))
	deps.RouteWrite(http.MethodPost, RouteDismiss, Group, deps.UserAndBot, serve(RouteDismiss, postDismiss))
	deps.RouteWrite(http.MethodPost, RouteProbe, Group, deps.UserBotAndService, serve(RouteProbe, postProbe))
	deps.RouteWrite(http.MethodPost, RouteRestartWindow, Group, deps.UserBotAndService, serve(RouteRestartWindow, postRestartWindow))
}

func serve(route string, h handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil {
			deps.NotWired(w, r)
			return
		}
		if missing := rt.problem(route); len(missing) > 0 {
			slog.Debug("deploy route dependencies are not wired", "route", route, "missing", missing)
			deps.NotWired(w, r)
			return
		}
		p, ok := auth.FromContext(r.Context())
		if !ok {
			writeErr(w, &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "principal_unknown"}})
			return
		}
		out, err := h(rt, p, r)
		if errors.Is(err, errUnreadableBody) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "reason": "unreadable_body"})
			return
		}
		var rej *rejected
		if errors.As(err, &rej) {
			writeRejection(w, rej.Rejection)
			return
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
}

func userOnly(p auth.Principal) error {
	if p.Kind != auth.User {
		return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "user_only"}}
	}
	return nil
}

func requireService(p auth.Principal, expected string) error {
	if p.Kind != auth.Service || p.ServiceID != expected {
		return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "service_only", "service": expected}}
	}
	return nil
}

func getStatus(rt *Runtime, _ auth.Principal, r *http.Request) (any, error) {
	return rt.Now.Status(r.Context())
}

func getWhatsNew(rt *Runtime, p auth.Principal, r *http.Request) (any, error) {
	if err := userOnly(p); err != nil {
		return nil, err
	}
	q := r.URL.Query()
	return rt.WhatsNew.WhatsNew(r.Context(), q.Get("from"), q.Get("to"), q.Get("lang"), q.Get("retry") == "1")
}

func postNow(rt *Runtime, _ auth.Principal, r *http.Request) (any, error) {
	if isWindows {
		return nil, windowsUnsupported("daemon update")
	}
	var b nowIn
	if err := decoded(axumjson.ReadOptional(r, &b)); err != nil {
		return nil, err
	}
	if err := deploynow.RefuseBotCaller(r.Header); err != nil {
		return nil, err
	}
	return rt.Now.Start(r.Context(), b.SHA)
}

func decodeAct(p auth.Principal, r *http.Request) (string, error) {
	var b actIn
	if err := decoded(axumjson.Read(r, &b)); err != nil {
		return "", err
	}
	return b.ID, userOnly(p)
}

func postEscalate(rt *Runtime, p auth.Principal, r *http.Request) (any, error) {
	var b escalateIn
	if err := decoded(axumjson.Read(r, &b)); err != nil {
		return nil, err
	}
	if err := userOnly(p); err != nil {
		return nil, err
	}
	v, err := rt.Wait.Escalate(r.Context(), b.ID, b.InterruptCall)
	if err != nil {
		return nil, err
	}
	if err := rt.Now.Actions.Kick(r.Context()); err != nil {
		slog.Warn("deploy wait escalated, but kicking the update job failed; the next scheduled round picks it up", "error", err)
	}
	return v, nil
}

func postDismiss(rt *Runtime, p auth.Principal, r *http.Request) (any, error) {
	id, err := decodeAct(p, r)
	if err != nil {
		return nil, err
	}
	return rt.Wait.Dismiss(r.Context(), id)
}

func botIsLive(ctx context.Context, s *db.CoreStore, id string) (bool, error) {
	live := false
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, botDeletedSQL, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		var deleted *string
		if err := rows.Scan(db.StrictDests(&deleted)...); err != nil {
			return err
		}
		live = deleted == nil
		return rows.Err()
	})
	return live, err
}

func postProbe(rt *Runtime, p auth.Principal, r *http.Request) (any, error) {
	if err := requireService(p, daemonSwap); err != nil {
		return nil, err
	}
	ctx, id := r.Context(), r.PathValue("id")
	live, err := botIsLive(ctx, rt.Store, id)
	if err != nil {
		return nil, err
	}
	if !live {
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: "bot"}
	}
	from := responder.DaemonSender
	out, err := rt.Prompt.PromptFromAPI(ctx, id, probeText, "daemon-swap-probe-"+db.NewULID(), nil, prompt.DaemonNoticeRelay(&from), false, nil)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func postRestartWindow(rt *Runtime, p auth.Principal, r *http.Request) (any, error) {
	var b swapWindowIn
	if err := decoded(axumjson.Read(r, &b)); err != nil {
		return nil, err
	}
	if err := requireService(p, daemonSwap); err != nil {
		return nil, err
	}
	owner, commit := strings.TrimSpace(b.Owner), strings.TrimSpace(b.Commit)
	if owner == "" || commit == "" {
		return nil, &ports.LcError{Kind: ports.LcBad, Message: "owner 與 commit 都必填"}
	}
	if !maint.ValidCommit(commit) {
		return nil, &ports.LcError{Kind: ports.LcBad, Message: "commit 要是 7～64 碼十六進位的 git sha"}
	}
	ttl := defaultTTLSecs
	if b.TTLSecs != nil {
		ttl = *b.TTLSecs
	}
	ctx, actor := r.Context(), deploynow.DaemonSwapActor
	id, err := swapwindow.ApprovalFor(ctx, rt.Store, owner, commit, actor, rt.RunningSHAFull)
	if err != nil {
		return nil, err
	}
	if b.Preflight {
		return preflight(ctx, rt, owner, id, commit)
	}
	v, err := rt.Acquire(ctx, maint.AcquireRequest{Resource: "restart", Owner: owner, ApprovalID: id, Commit: &commit, TTLSecs: ttl, RequireIdle: true})
	if err == nil {
		safety, _ := v["safety"].(map[string]any)
		escalated, _ := safety["escalated"].(bool)
		rt.Wait.Observe(ctx, owner, id, commit, escalated, nil)
		return v, nil
	}
	refused := lcOf(err)
	rt.Wait.Observe(ctx, owner, id, commit, false, refused)
	if !swapwindow.KeepAfter(err) && !swapwindow.HeldByApproval(err, id) {
		why := "沒拿到窗口"
		_, _ = store.DecideApprovalFrom(ctx, rt.Store, id, "approved", "revoked", actor, &why, nil)
	}
	return nil, refused
}

func preflight(ctx context.Context, rt *Runtime, owner, approvalID, commit string) (any, error) {
	safety, err := rt.Safety(ctx, approvalID, owner)
	if err != nil {
		return nil, lcOf(err)
	}
	if safety["phone_blocks"] != true {
		return map[string]any{"preflight": true, "ready": true}, nil
	}
	refused := ports.NewLcConflict("the phone is in use; wait until it is put down", map[string]any{"reason": "not_idle", "safety": safety})
	rt.Wait.Observe(ctx, owner, approvalID, commit, false, refused)
	return nil, refused
}

func lcOf(err error) *ports.LcError {
	var lc *ports.LcError
	if errors.As(err, &lc) {
		return lc
	}
	var m *maint.Error
	if !errors.As(err, &m) {
		return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	switch m.Kind {
	case "conflict":
		return ports.NewLcConflict(m.Msg, m.Detail)
	case "bad":
		return &ports.LcError{Kind: ports.LcBad, Message: m.Msg}
	case "not_found":
		return &ports.LcError{Kind: ports.LcNotFound, Message: "approval"}
	case "unavailable":
		return &ports.LcError{Kind: ports.LcUnavailable, Message: m.Msg, Body: m.Detail}
	}
	return &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprint(m)}
}
