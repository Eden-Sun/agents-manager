package core

import (
	"context"
	"errors"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kidscache"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

const Group = "core"

type Stopper interface {
	StopBot(ctx context.Context, bot ports.BotID) (bool, error)
	InterruptTurn(ctx context.Context, bot ports.BotID, expect *ports.TurnID) error
	AbortTurns(ctx context.Context, bot ports.BotID, target *stop.AbortTarget) (stop.AbortResult, error)
}

type QueuedSender interface {
	SendQueuedNow(ctx context.Context, bot ports.BotID, expectRun *ports.RunID) error
}

type Withdrawer interface {
	WithdrawTurn(ctx context.Context, turn ports.TurnID) (start.WithdrawnPrompt, error)
	WithdrawTurnBySender(ctx context.Context, turn ports.TurnID, sender string) error
}

type Abandoner interface {
	AbandonTurn(ctx context.Context, turn ports.TurnID) error
}

type Runtime struct {
	Store     *db.CoreStore
	Tasks     ports.BgTasks
	Stop      Stopper
	Queued    QueuedSender
	Withdraw  Withdrawer
	Abandon   Abandoner
	Prompt    Prompter
	Starting  StartingPrompter
	Drafts    DraftSubmitter
	Typist    Typist
	Draft     DraftReader
	Inbox     HookInbox
	Hooks     HookSink
	Agents    AgentsReader
	Recheck   Rechecker
	KeepWarm  KeepWarmSkipper
	Compact   Compactor
	Suggest   SuggestionAccepter
	Terminal  TerminalSource
	Login     BotLogin
	LowPrio   LowPriorityPress
	Policy    relay.Policy
	Cluster   ClusterSource
	Sessions  HostSessions
	Reconcile HostReconciler
	Followups FollowupViewer

	PendingLocal  PendingTranscripts
	PendingRemote PendingRemoteTail
	CodexAsync    CodexAsyncSnapshots
	Jev           JevHints
	APIUsage      APIUsagePorts

	Emit       func(kind string, payload map[string]any)
	Config     ConfigWriter
	Views      Views
	Hosts      Hosts
	Relocator  Relocator
	Deputy     DeputyValidator
	Projects   ProjectHooks
	ExpertGate func(host string) sync.Locker
	Locks      ports.BotLock
	Guards     DeleteGuards
	Intents    DeleteIntents
	Lifecycle  DeleteLifecycle
	Cleanup    DeleteCleanup
	Creation   BotCreation
	Patching   BotPatching
	Bots       BotLifecycle
	Caller     func(r *http.Request) string
	Relay      *relay.Deps
	Attach     AttachmentFiles
	Port       uint16

	APISessions APISessions

	Statuslines kidscache.StatuslineReader
}

var runtime atomic.Pointer[Runtime]

var ErrMissingDeps = errors.New("api/core: missing dependency")

func Configure(rt Runtime) error {
	if rt.Store == nil || rt.Tasks == nil || rt.Stop == nil || rt.Queued == nil || rt.Withdraw == nil || rt.Abandon == nil ||
		rt.Prompt == nil || rt.Starting == nil || rt.Drafts == nil || rt.Typist == nil || rt.Draft == nil ||
		rt.Inbox == nil || rt.Hooks == nil || rt.Agents == nil || rt.Recheck == nil {
		return ErrMissingDeps
	}
	runtime.Store(&rt)
	return nil
}

func reset() { runtime.Store(nil) }

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/stop", Group, deps.UserAndBot, ready(stopBot))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/interrupt", Group, deps.UserAndBot, ready(interruptBot))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/abort", Group, deps.UserAndBot, ready(abortBot))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/send-queued-now", Group, deps.UserOnly, ready(sendQueuedNow))
}

func ready(h func(http.ResponseWriter, *http.Request, *Runtime)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := runtime.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		h(w, r, rt)
	})
}

func writeErr(w http.ResponseWriter, err error) {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": err.Error()})
		return
	}
	status := lc.HTTPStatus()
	body := lc.Body
	switch lc.Kind {
	case ports.LcNotFound:
		body = map[string]any{"error": "not_found", "what": lc.Message}
	case ports.LcBad:
		body = map[string]any{"error": "bad_request", "message": lc.Message}
	case ports.LcUpstream:
		body = map[string]any{"error": "upstream", "message": upstreamMessage(lc)}
	case ports.LcUnavailable:
		retry := int64(10)
		if v, ok := asInt(body["retry_after_secs"]); ok {
			retry = v
		}
		w.Header().Set("Retry-After", strconv.FormatInt(max(retry, 1), 10))
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
	}
	if body == nil {
		body = map[string]any{}
	}
	writeJSON(w, status, body)
}

func upstreamMessage(lc *ports.LcError) string {
	if lc.Message == "" && lc.Cause != nil {
		return lc.Cause.Error()
	}
	return lc.Message
}

func asInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		if n == float64(int64(n)) {
			return int64(n), true
		}
	}
	return 0, false
}

func bad(msg string) *ports.LcError { return &ports.LcError{Kind: ports.LcBad, Message: msg} }

func optionalBody(r *http.Request, fields map[string]axumjson.Field) (present, ok bool) {
	if r.Header.Get("Content-Type") == "" {
		return false, true
	}
	return true, axumjson.Decode(r, fields)
}

func principal(r *http.Request) auth.Principal {
	p, _ := auth.FromContext(r.Context())
	return p
}

func stopBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	had, err := rt.Stop.StopBot(context.WithoutCancel(r.Context()), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if !had {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func interruptBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var turn *string
	if _, ok := optionalBody(r, map[string]axumjson.Field{"turn_id": {Dst: &turn}}); !ok {
		deps.Proxy(w, r)
		return
	}
	if err := rt.Stop.InterruptTurn(r.Context(), r.PathValue("id"), turn); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func abortBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	q := r.URL.Query()
	runID, hasRun := q["expected_run_id"]
	turnID, hasTurn := q["expected_turn_id"]
	var target *stop.AbortTarget
	switch {
	case !hasRun && !hasTurn:
	case hasRun && hasTurn && runID[0] != "" && turnID[0] != "":
		target = &stop.AbortTarget{RunID: runID[0], TurnID: turnID[0]}
	default:
		writeErr(w, bad("expected_run_id and expected_turn_id must be given together"))
		return
	}
	out, err := rt.Stop.AbortTurns(r.Context(), r.PathValue("id"), target)
	if err != nil {
		writeErr(w, err)
		return
	}
	aborted := out.Aborted
	if aborted == nil {
		aborted = []ports.TurnID{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"aborted": aborted, "keys_sent": out.KeysSent, "key_error": out.KeyError})
}

func sendQueuedNow(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var expect *string
	if _, ok := optionalBody(r, map[string]axumjson.Field{"expect_run_id": {Dst: &expect}}); !ok {
		deps.Proxy(w, r)
		return
	}
	if err := rt.Queued.SendQueuedNow(r.Context(), r.PathValue("id"), expect); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true})
}
