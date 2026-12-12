package supapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
)

const group = "supervisor"

const maxBody = 2 << 20

type handlerFunc func(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error)

func init() {
	deps.RouteGroup("/api/supervisor", group, deps.UserBotAndService, serve(getSupervisor))
	deps.RouteGroup("/api/supervisor/health", group, deps.UserBotAndService, serve(getHealth))
	deps.RouteGroup("/api/supervisor/handoff", group, deps.UserAndBot, serve(getHandoff))
	deps.RouteGroup("/api/supervisor/inbox", group, deps.UserAndBot, serve(getInbox))
	deps.RouteGroup("/api/supervisor/state", group, deps.UserBotAndService, serve(getSanitizedState))
	deps.RouteGroup("/api/supervisor/persona", group, deps.UserAndBot, serve(getPersona))
	deps.RouteGroup("/api/supervisor/build-inputs", group, deps.UserAndBot, serve(getBuildInputs))
	deps.RouteGroup("/api/supervisor/maintenance/safety", group, deps.UserBotAndService, serve(getMaintenanceSafety))
	deps.RouteWrite(http.MethodPut, "/api/supervisor/handoff", group, deps.UserAndBot, serve(putHandoff))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/inbox/{id}/ack", group, deps.UserAndBot, serve(postInboxAck))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/ops-alerts", group, deps.UserAndBot, serve(postOpsAlert))
	deps.RouteWrite(http.MethodPut, "/api/supervisor/persona", group, deps.UserAndBot, serve(putPersona))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/persona/adopt-embedded", group, deps.UserAndBot, serve(postPersonaAdopt))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/setup", group, deps.UserAndBot, serve(postSetup))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/start", group, deps.UserAndBot, serve(postStart))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/stop", group, deps.UserAndBot, serve(postStop))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/fallback", group, deps.UserAndBot, serve(postFallback))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/assignments", group, deps.UserAndBot, serve(postAssignment))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/assignments/{id}/review", group, deps.UserAndBot, serve(postReview))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/approvals", group, deps.UserAndBot, serve(postApproval))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/approvals/{id}/decide", group, deps.UserAndBot, serve(postApprovalDecision))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/leases/{resource}/acquire", group, deps.UserAndBot, serve(postLeaseAcquire))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/leases/{resource}/renew", group, deps.UserBotAndService, serve(postLeaseRenew))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/leases/{resource}/release", group, deps.UserBotAndService, serve(postLeaseRelease))
}

func serve(h handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		p, ok := auth.FromContext(r.Context())
		if !ok {
			writeLc(w, &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "principal_unknown"}})
			return
		}
		ctx := withPrincipal(r.Context(), p)
		out, err := h(ctx, rt, r.WithContext(ctx))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
}

type principalKey struct{}

func withPrincipal(ctx context.Context, p auth.Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

func principalOf(ctx context.Context) (auth.Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(auth.Principal)
	return p, ok
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		slog.Warn("supervisor 回應序列化失敗", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeErr(w http.ResponseWriter, err error) {
	var br *bodyRejection
	if errors.As(err, &br) {
		writeBodyRejection(w, br)
		return
	}
	var lc *ports.LcError
	if errors.As(err, &lc) {
		writeLc(w, lc)
		return
	}
	var m *maint.Error
	if errors.As(err, &m) {
		switch m.Kind {
		case "bad":
			writeLc(w, bad(m.Msg))
			return
		case "not_found":
			writeLc(w, notFound("approval"))
			return
		case "conflict":
			writeLc(w, conflict(m.Msg, m.Detail))
			return
		}
	}
	writeLc(w, up(err))
}

func writeLc(w http.ResponseWriter, e *ports.LcError) {
	switch e.Kind {
	case ports.LcNotFound:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": e.Message})
	case ports.LcBad:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": e.Message})
	case ports.LcUpstream:
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": e.Error()})
	case ports.LcUnavailable:
		retry := int64(10)
		if v, ok := e.Body["retry_after_secs"]; ok {
			if n, ok := asInt64(v); ok {
				retry = n
			}
		}
		if retry < 1 {
			retry = 1
		}
		w.Header().Set("Retry-After", strconv.FormatInt(retry, 10))
		writeJSON(w, http.StatusServiceUnavailable, nonNilBody(e.Body))
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
		writeJSON(w, e.HTTPStatus(), nonNilBody(e.Body))
	default:
		writeJSON(w, e.HTTPStatus(), nonNilBody(e.Body))
	}
}

func nonNilBody(b map[string]any) map[string]any {
	if b == nil {
		return map[string]any{}
	}
	return b
}

func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		if n == float64(int64(n)) {
			return int64(n), true
		}
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	}
	return 0, false
}

func up(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
}

func bad(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBad, Message: message}
}

func notFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func conflict(reason string, extra map[string]any) *ports.LcError {
	return ports.NewLcConflict(reason, extra)
}

func forbiddenBody(body map[string]any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: body}
}

func notWired(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{
		"error": "unavailable", "reason": "not_wired", "what": what, "retryable": false,
	}}
}

func proofOf(r *http.Request) responder.Proof {
	return responder.Proof{BotIDHeader: headerValue(r.Header, "X-AM-Bot-Id"), TokenHeader: headerValue(r.Header, "X-AM-Bot-Token")}
}

func headerValue(h http.Header, name string) *string {
	vals := h.Values(name)
	if len(vals) == 0 {
		return nil
	}
	v := vals[0]
	if !visibleASCII(v) {
		v = ""
	}
	return &v
}

func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\t' && (c < 0x20 || c > 0x7e) {
			return false
		}
	}
	return true
}

type bodyRejection struct {
	status  int
	message string
}

func (b *bodyRejection) Error() string { return b.message }

func decodeBody(r *http.Request, v any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return &bodyRejection{status: http.StatusRequestEntityTooLarge, message: "Failed to buffer the request body: length limit exceeded"}
	}
	mt, _, perr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if perr != nil || !(mt == "application/json" || (strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json"))) {
		return &bodyRejection{status: http.StatusUnsupportedMediaType, message: "Expected request with `Content-Type: application/json`"}
	}
	if !json.Valid(raw) {
		return &bodyRejection{status: http.StatusBadRequest, message: "Failed to parse the request body as JSON"}
	}
	if err := serdejson.Unmarshal(raw, v); err != nil {
		return &bodyRejection{status: http.StatusUnprocessableEntity, message: "Failed to deserialize the JSON body into the target type: " + strings.TrimPrefix(err.Error(), "serdejson: ")}
	}
	return nil
}

func decodeOptional(r *http.Request, v any) (bool, error) {
	if len(r.Header.Values("Content-Type")) == 0 {
		return false, nil
	}
	return true, decodeBody(r, v)
}

func writeBodyRejection(w http.ResponseWriter, b *bodyRejection) {
	writeJSON(w, b.status, map[string]any{"error": "bad_request", "message": b.message})
}
