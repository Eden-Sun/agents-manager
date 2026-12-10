package cclass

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
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const group = "cclass"

const maxBody = 2 << 20

type request struct {
	*http.Request
	rt        *Runtime
	principal auth.Principal
}

type response struct {
	status  int
	body    any
	headers map[string]string
}

type handlerFunc func(ctx context.Context, q request) (any, error)

func routeGet(pattern string, a deps.Access, h handlerFunc) {
	deps.RouteGroup(pattern, group, a, serve(h))
}

func routeWrite(method, pattern string, a deps.Access, h handlerFunc) {
	deps.RouteWrite(method, pattern, group, a, serve(h))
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
			writeLc(w, forbidden(map[string]any{"error": "forbidden", "reason": "principal_unknown"}))
			return
		}
		out, err := h(r.Context(), request{Request: r, rt: rt, principal: p})
		if err != nil {
			writeErr(w, err)
			return
		}
		if resp, ok := out.(response); ok {
			for k, v := range resp.headers {
				w.Header().Set(k, v)
			}
			if resp.body == nil {
				w.WriteHeader(resp.status)
				return
			}
			writeJSON(w, resp.status, resp.body)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
}

func (q request) userOnly() error {
	if q.principal.Kind != auth.User {
		return forbidden(map[string]any{"error": "forbidden", "reason": "user_only"})
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		slog.Warn("cclass 回應序列化失敗", "error", err)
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
		writeJSON(w, br.status, map[string]any{"error": "bad_request", "message": br.message})
		return
	}
	var lc *ports.LcError
	if errors.As(err, &lc) {
		writeLc(w, lc)
		return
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
		if n, ok := e.Body["retry_after_secs"].(int64); ok {
			retry = n
		}
		if retry < 1 {
			retry = 1
		}
		w.Header().Set("Retry-After", strconv.FormatInt(retry, 10))
		writeJSON(w, http.StatusServiceUnavailable, nonNil(e.Body))
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
		writeJSON(w, e.HTTPStatus(), nonNil(e.Body))
	default:
		writeJSON(w, e.HTTPStatus(), nonNil(e.Body))
	}
}

func nonNil(b map[string]any) map[string]any {
	if b == nil {
		return map[string]any{}
	}
	return b
}

func up(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
}

func bad(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBad, Message: message}
}

func badValue(body map[string]any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBadValue, Body: body}
}

func notFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func forbidden(body map[string]any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: body}
}

func notWired(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{
		"error": "unavailable", "reason": "not_wired", "what": what, "retryable": false,
	}}
}

func cfgErr(err error) error {
	if errors.Is(err, config.ErrConfigChangedOnDisk) {
		return ports.NewLcConflict("config_changed_on_disk", map[string]any{
			"config_written": false, "retryable": true,
			"message": "config.toml 在這次寫入之前被手改了，這次沒有寫入；請重送同一個請求",
		})
	}
	var lc *ports.LcError
	if errors.As(err, &lc) {
		return lc
	}
	return up(err)
}

type bodyRejection struct {
	status  int
	message string
}

func (b *bodyRejection) Error() string { return b.message }

func decodeBody(r *http.Request, v any) error {
	return decodeBodyWith(r, v, serdejson.UnmarshalOptions{})
}

func decodeBodyDefault(r *http.Request, v any) error {
	return decodeBodyWith(r, v, serdejson.UnmarshalOptions{DefaultMissingFields: true})
}

func decodeBodyWith(r *http.Request, v any, opts serdejson.UnmarshalOptions) error {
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
	if err := serdejson.UnmarshalWithOptions(raw, v, opts); err != nil {
		return rejectData(strings.TrimPrefix(err.Error(), "serdejson: "))
	}
	return nil
}

func rejectData(message string) *bodyRejection {
	return &bodyRejection{status: http.StatusUnprocessableEntity, message: "Failed to deserialize the JSON body into the target type: " + message}
}

func decodeOptional(r *http.Request, v any) (bool, error) {
	if len(r.Header.Values("Content-Type")) == 0 {
		return false, nil
	}
	return true, decodeBody(r, v)
}
