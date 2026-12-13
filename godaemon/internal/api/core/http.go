package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const group = "core"

type handlerFunc func(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error)

func read(pattern string, h handlerFunc) {
	deps.RouteGroup(pattern, group, deps.UserAndBot, serve(h))
}

func write(method, pattern string, h handlerFunc) {
	deps.RouteWrite(method, pattern, group, deps.UserAndBot, serve(h))
}

func serve(h handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := runtime.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		p, ok := auth.FromContext(r.Context())
		if !ok {
			writeErr(w, &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "principal_unknown"}})
			return
		}
		ctx := withPrincipal(r.Context(), p)
		if isWriteMethod(r.Method) {
			bot, service := verifiedCaller(ctx, rt, p)
			ctx = configcheck.WithHTTPCaller(ctx, configcheck.DescribeRequest(r, bot, service))
		}
		req := r.WithContext(ctx)
		out, err := h(ctx, rt, req)
		if errors.Is(err, errUnreadableBody) {
			axumbody.Unreadable(w, req)
			return
		}
		if err != nil {
			writeServeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
}

func isWriteMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

func verifiedCaller(ctx context.Context, rt *Runtime, p auth.Principal) (bot, service *string) {
	switch p.Kind {
	case auth.Child:
		if p.ChildID != "" {
			return &p.ChildID, nil
		}
	case auth.Service:
		if p.ServiceID != "" {
			return nil, &p.ServiceID
		}
	case auth.Bot:
		var found *db.Bot
		_ = rt.Store.Read(func(q db.CoreConn) (err error) {
			found, err = db.Fetch[db.Bot](ctx, q, p.BotID)
			return err
		})
		if found != nil && found.DeletedAt == nil {
			s := fmt.Sprintf("%s(%s)", found.ID, found.Name)
			return &s, nil
		}
	case auth.Unauthenticated, auth.User:
	}
	return nil, nil
}

type principalKey struct{}

func withPrincipal(ctx context.Context, p auth.Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

func principalOf(ctx context.Context) auth.Principal {
	p, _ := ctx.Value(principalKey{}).(auth.Principal)
	return p
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		slog.Warn("core 回應序列化失敗", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

var errNoContent = errors.New("no content")

func writeServeErr(w http.ResponseWriter, err error) {
	if errors.Is(err, errNoContent) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var br *bodyRejection
	if errors.As(err, &br) {
		if br.status == http.StatusRequestEntityTooLarge {
			writeText(w, br.status, br.message)
			return
		}
		writeJSON(w, br.status, rejectionJSON(br.message))
		return
	}
	var lc *ports.LcError
	if errors.As(err, &lc) {
		writeErr(w, lc)
		return
	}
	writeErr(w, up(err))
}

func up(err error) *ports.LcError {
	var lc *ports.LcError
	if errors.As(err, &lc) && lc.Kind == ports.LcUpstream {
		return &ports.LcError{Kind: ports.LcUpstream, Message: upstreamMessage(lc)}
	}
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
}

func upMsg(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: message}
}

func notFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func conflict(reason string, extra map[string]any) *ports.LcError {
	return ports.NewLcConflict(reason, extra)
}

func forbidden(reason string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": reason}}
}

func notWired(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{
		"error": "unavailable", "reason": "not_wired", "what": what, "retryable": false,
	}}
}

type bodyRejection struct {
	status  int
	message string
}

func (b *bodyRejection) Error() string { return b.message }

var errUnreadableBody = errors.New("the request body could not be read")

func decodeBody(r *http.Request, v any) error {
	rej, err := axumjson.Read(r, v)
	if err != nil {
		return errUnreadableBody
	}
	if rej.Status != 0 {
		return &bodyRejection{status: rej.Status, message: rej.Message}
	}
	return nil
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

func principal(r *http.Request) auth.Principal {
	p, _ := auth.FromContext(r.Context())
	return p
}
