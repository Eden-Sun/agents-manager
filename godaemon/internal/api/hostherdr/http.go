package hostherdr

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrintegration"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrupgrade"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	group   = "hostherdr"
	maxBody = 2 << 20
)

type Runtime struct {
	Upgrade     *herdrupgrade.Service
	Integration *herdrintegration.Service
	UpgradeGaps func() []string
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) { current.Store(&rt) }

func Reset() { current.Store(nil) }

type handlerFunc func(rt *Runtime, r *http.Request) (status int, body any, err error)

func serve(wired func(*Runtime) bool, h handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil || !wired(rt) {
			deps.Proxy(w, r)
			return
		}
		status, body, err := h(rt, r)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, status, body)
	})
}

func uiOnly(message string, h handlerFunc) handlerFunc {
	return func(rt *Runtime, r *http.Request) (int, any, error) {
		p, ok := auth.FromContext(r.Context())
		if !ok || p.Kind != auth.User {
			return 0, nil, &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{
				"error": "forbidden", "reason": "ui_only", "message": message,
			}}
		}
		return h(rt, r)
	}
}

type bodyRejection struct {
	status  int
	message string
}

func (b *bodyRejection) Error() string { return b.message }

func decodeOptional(r *http.Request, v any) error {
	if len(r.Header.Values("Content-Type")) == 0 {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return &bodyRejection{http.StatusRequestEntityTooLarge, "Failed to buffer the request body: length limit exceeded"}
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !(mt == "application/json" || (strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json"))) {
		return &bodyRejection{http.StatusUnsupportedMediaType, "Expected request with `Content-Type: application/json`"}
	}
	if !json.Valid(raw) {
		return &bodyRejection{http.StatusBadRequest, "Failed to parse the request body as JSON"}
	}
	if err := serdejson.UnmarshalWithOptions(raw, v, serdejson.UnmarshalOptions{DefaultMissingFields: true}); err != nil {
		return &bodyRejection{http.StatusUnprocessableEntity, "Failed to deserialize the JSON body into the target type: " + strings.TrimPrefix(err.Error(), "serdejson: ")}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		slog.Warn("hostherdr 回應序列化失敗", "error", err)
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
	if !errors.As(err, &lc) {
		lc = &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	switch lc.Kind {
	case ports.LcNotFound:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": lc.Message})
	case ports.LcBad:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": lc.Message})
	case ports.LcUpstream:
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": lc.Error()})
	case ports.LcUnavailable:
		retry := int64(10)
		if n, ok := lc.Body["retry_after_secs"].(int64); ok {
			retry = max(n, 1)
		}
		w.Header().Set("Retry-After", strconv.FormatInt(retry, 10))
		writeJSON(w, http.StatusServiceUnavailable, lc.Body)
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
		writeJSON(w, lc.HTTPStatus(), lc.Body)
	default:
		writeJSON(w, lc.HTTPStatus(), lc.Body)
	}
}
