package shadow

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

const DefaultP2Groups = "lineage,drafts,prefs,readmarks,ledger,outbox,misc,misc-writes,share"

type P2HTTPDriverOptions struct {
	P2Groups       string
	Handler        http.Handler
	StateMachine   Driver
	UIToken        string
	FleetOperators func(ctx context.Context) []string
}

type P2HTTPDriver struct {
	opts       P2HTTPDriverOptions
	mu         sync.Mutex
	ready      bool
	workDir    string
	handler    http.Handler
	emitSrv    *httptest.Server
	uiToken    string
	prevDeps   *deps.Deps
	prevGroups string
	hadGroups  bool
	restoreNow func()
	skipped    bool
}

func NewP2HTTPDriver(opts P2HTTPDriverOptions) *P2HTTPDriver {
	if opts.P2Groups == "" {
		opts.P2Groups = DefaultP2Groups
	}
	if opts.UIToken == "" {
		opts.UIToken = "shadow-replay-ui-token"
	}
	return &P2HTTPDriver{opts: opts, uiToken: opts.UIToken}
}

func (d *P2HTTPDriver) ensureInit(env *Env) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ready {
		return nil
	}
	d.workDir = env.WorkDir
	d.prevDeps = deps.Current()
	d.prevGroups, d.hadGroups = os.LookupEnv(deps.P2GroupsEnv)
	_ = os.Setenv(deps.P2GroupsEnv, d.opts.P2Groups)
	d.restoreNow = db.SetNowFunc(env.Clock.Now)

	const secret = "shadow-replay-gateway-secret"
	d.emitSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != deps.EmitPath || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get(access.GatewaySecretHeader) != secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var msg struct {
			Kind    string `json:"kind"`
			Payload any    `json:"payload"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if msg.Kind == "bot_read_seen" {
			env.RecordSideEffect(msg.Kind, msg.Payload)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = env.Events.EmitPayload(r.Context(), msg.Kind, msg.Payload)
		if msg.Kind == "kind_prefs_changed" {
			env.RecordSideEffect("upstream_update_refresh", msg.Payload)
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	emitter, err := deps.NewEmitter(d.emitSrv.URL, secret)
	if err != nil {
		d.emitSrv.Close()
		d.restoreNow()
		return err
	}
	deps.SetEmitter(emitter)

	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" && r.Method == http.MethodGet {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		d.skipped = true
		w.WriteHeader(http.StatusNotImplemented)
	})

	deps.Configure(deps.Deps{
		DB:             env.DB,
		DataDir:        env.WorkDir,
		UIToken:        auth.Fixed(d.uiToken),
		FleetOperators: d.opts.FleetOperators,
		Upstream:       upstream,
	})

	if d.opts.Handler != nil {
		d.handler = d.opts.Handler
	} else {
		d.handler = routes.Handler(upstream)
	}
	d.ready = true
	return nil
}

func (d *P2HTTPDriver) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.ready {
		return nil
	}
	if d.restoreNow != nil {
		d.restoreNow()
		d.restoreNow = nil
	}
	if d.workDir != "" {
		db.CloseSharedRW(d.workDir)
	}
	deps.SetEmitter(nil)
	if d.prevDeps != nil {
		deps.Configure(*d.prevDeps)
	} else {
		deps.Reset()
	}
	if d.hadGroups {
		_ = os.Setenv(deps.P2GroupsEnv, d.prevGroups)
	} else {
		_ = os.Unsetenv(deps.P2GroupsEnv)
	}
	if d.emitSrv != nil {
		d.emitSrv.Close()
	}
	d.ready = false
	return nil
}

func (d *P2HTTPDriver) FilterUnattributedWS() bool {
	return d.opts.StateMachine == nil
}

func (d *P2HTTPDriver) Handle(ctx context.Context, env *Env, entry TraceEntry) (bool, error) {
	if err := d.ensureInit(env); err != nil {
		return false, err
	}
	if entry.Kind == "http" {
		return d.handleHTTP(ctx, env, entry)
	}
	if d.opts.StateMachine != nil {
		return d.opts.StateMachine.Handle(ctx, env, entry)
	}
	return false, nil
}

func (d *P2HTTPDriver) handleHTTP(ctx context.Context, env *Env, entry TraceEntry) (bool, error) {
	h, err := entry.AsHTTP()
	if err != nil {
		return false, err
	}
	query := ""
	target := h.Path
	if h.Query != nil && *h.Query != "" {
		query = *h.Query
		target += "?" + query
	}
	target = env.IDs.Forward(target)

	var bodyReader io.Reader
	omittedReq := false
	if len(h.ReqBody) > 0 && string(h.ReqBody) != "null" {
		if isOmittedBody(h.ReqBody) {
			omittedReq = true
		} else {
			bodyReader = strings.NewReader(env.IDs.Forward(string(h.ReqBody)))
		}
	}

	req := httptest.NewRequest(h.Method, target, bodyReader).WithContext(ctx)
	redactedBotCred := false
	for k, v := range h.ReqHeaders {
		lower := strings.ToLower(k)
		if lower == "host" || lower == "content-length" {
			continue
		}
		if lower == "x-am-token" && v == redactedMarker {
			req.Header.Set("X-AM-Token", d.uiToken)
			continue
		}
		if lower == "x-am-bot-token" && v == redactedMarker {
			redactedBotCred = true
		}
		req.Header.Set(k, v)
	}
	if req.Header.Get("X-AM-Token") == "" && req.Header.Get("X-AM-Bot-Token") == "" && req.Header.Get("X-AM-Service-Token") == "" {
		req.Header.Set("X-AM-Token", d.uiToken)
	}
	if bodyReader != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	owned, group, pattern := deps.IsGoOwnedRoute(req)
	captured := CapturedHTTP{
		Seq:            entry.Seq,
		StartedMS:      entry.StartedMS,
		TSMs:           entry.TSMs,
		Window:         env.CurrentWindow(),
		Method:         h.Method,
		Path:           h.Path,
		Query:          query,
		RouteOwnedByGo: owned,
		RouteGroup:     group,
		RoutePattern:   pattern,
		ExpectedStatus: h.Status,
		ExpectedBody:   h.ResBody,
	}

	if omittedReq {
		captured.Skipped = true
		captured.SkipReason = "omitted_request_body"
		env.RecordHTTP(captured)
		return false, nil
	}
	if redactedBotCred {
		captured.Skipped = true
		captured.SkipReason = "redacted_bot_token"
		captured.RouteOwnedByGo = false
		env.RecordHTTP(captured)
		return false, nil
	}

	d.skipped = false
	rec := httptest.NewRecorder()
	d.handler.ServeHTTP(rec, req)
	if d.skipped {
		captured.Skipped = true
		if owned {
			captured.SkipReason = "fallback_to_upstream_on_go_owned_route"
		} else {
			captured.SkipReason = "route_not_in_go"
		}
		env.RecordHTTP(captured)
		return false, nil
	}

	captured.ActualStatus = rec.Code
	captured.ActualBody = append([]byte(nil), rec.Body.Bytes()...)
	if learnsIDs(h.Method, h.Status, rec.Code, h.ResBody) {
		env.IDs.Learn(h.ResBody, captured.ActualBody)
	} else if comparableResponse(h.Status, rec.Code, h.ResBody) {
		env.IDs.observe(h.ResBody, captured.ActualBody, false)
	}
	env.RecordHTTP(captured)
	return true, nil
}

func learnsIDs(method string, expectedStatus, actualStatus int, expectedBody json.RawMessage) bool {
	return method != http.MethodGet && method != http.MethodHead && comparableResponse(expectedStatus, actualStatus, expectedBody)
}

func comparableResponse(expectedStatus, actualStatus int, expectedBody json.RawMessage) bool {
	return actualStatus == expectedStatus && len(expectedBody) > 0 && !isOmittedBody(expectedBody)
}
