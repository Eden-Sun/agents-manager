package shadow

import (
	"bytes"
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
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

const DefaultP2Groups = "lineage,drafts,prefs,readmarks,ledger,outbox,misc"

type P2HTTPDriverOptions struct {
	P2Groups       string
	Handler        http.Handler
	StateMachine   Driver
	UIToken        string
	FleetOperators []string
}

type P2HTTPDriver struct {
	opts       P2HTTPDriverOptions
	mu         sync.Mutex
	ready      bool
	handler    http.Handler
	emitSrv    *httptest.Server
	uiToken    string
	prevDeps   *deps.Deps
	prevGroups string
	hadGroups  bool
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
	d.prevDeps = deps.Current()
	d.prevGroups, d.hadGroups = os.LookupEnv(deps.P2GroupsEnv)
	_ = os.Setenv(deps.P2GroupsEnv, d.opts.P2Groups)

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
		_, _ = env.Events.EmitPayload(r.Context(), msg.Kind, msg.Payload)
		w.WriteHeader(http.StatusNoContent)
	}))

	emitter, err := deps.NewEmitter(d.emitSrv.URL, secret)
	if err != nil {
		d.emitSrv.Close()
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

func (d *P2HTTPDriver) Handle(ctx context.Context, env *Env, entry TraceEntry) (bool, error) {
	if err := d.ensureInit(env); err != nil {
		return false, err
	}
	if entry.Kind == "http" {
		return d.handleHTTP(ctx, entry)
	}
	if d.opts.StateMachine != nil {
		return d.opts.StateMachine.Handle(ctx, env, entry)
	}
	return false, nil
}

func (d *P2HTTPDriver) handleHTTP(ctx context.Context, entry TraceEntry) (bool, error) {
	h, err := entry.AsHTTP()
	if err != nil {
		return false, err
	}
	target := h.Path
	if h.Query != nil && *h.Query != "" {
		target += "?" + *h.Query
	}
	var bodyReader io.Reader
	if len(h.ReqBody) > 0 && string(h.ReqBody) != "null" {
		var omitted struct {
			Omitted bool `json:"omitted"`
		}
		if json.Unmarshal(h.ReqBody, &omitted) == nil && omitted.Omitted {
			return false, nil
		}
		bodyReader = bytes.NewReader(h.ReqBody)
	}
	req := httptest.NewRequest(h.Method, target, bodyReader).WithContext(ctx)
	for k, v := range h.ReqHeaders {
		lower := strings.ToLower(k)
		if lower == "host" || lower == "content-length" {
			continue
		}
		if lower == "x-am-token" && v == redactedMarker {
			req.Header.Set("X-AM-Token", d.uiToken)
			continue
		}
		req.Header.Set(k, v)
	}
	if req.Header.Get("X-AM-Token") == "" && req.Header.Get("X-AM-Bot-Token") == "" && req.Header.Get("X-AM-Service-Token") == "" {
		req.Header.Set("X-AM-Token", d.uiToken)
	}
	if bodyReader != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	d.skipped = false
	rec := httptest.NewRecorder()
	d.handler.ServeHTTP(rec, req)
	if d.skipped {
		return false, nil
	}
	return true, nil
}
