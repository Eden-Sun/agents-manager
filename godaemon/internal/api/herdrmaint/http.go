package herdrmaint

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

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
)

const maxBody = 2 << 20

type handlerFunc func(ctx context.Context, rt *Runtime, r *http.Request) (any, error)

func serve(gaps func(*Runtime) []string, h handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		if missing := gaps(rt); len(missing) > 0 {
			slog.Debug("herdr maintenance route is not wired yet; forwarding", "path", r.URL.Path, "missing", missing)
			deps.Proxy(w, r)
			return
		}
		out, err := h(r.Context(), rt, r)
		if errors.Is(err, ErrNotWired) {
			slog.Debug("herdr maintenance route reached an unwired dependency; forwarding", "path", r.URL.Path, "error", err)
			deps.Proxy(w, r)
			return
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		slog.Warn("herdr maintenance 回應序列化失敗", "error", err)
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
		lc = up(err)
	}
	body := lc.Body
	if body == nil {
		body = map[string]any{}
	}
	switch lc.Kind {
	case ports.LcNotFound:
		body = map[string]any{"error": "not_found", "what": lc.Message}
	case ports.LcBad:
		body = map[string]any{"error": "bad_request", "message": lc.Message}
	case ports.LcUpstream:
		body = map[string]any{"error": "upstream", "message": lc.Error()}
	case ports.LcUnavailable:
		w.Header().Set("Retry-After", strconv.FormatInt(retryAfter(body), 10))
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
	}
	writeJSON(w, lc.HTTPStatus(), body)
}

func retryAfter(body map[string]any) int64 {
	retry := int64(10)
	switch n := body["retry_after_secs"].(type) {
	case int:
		retry = int64(n)
	case int64:
		retry = n
	case uint64:
		retry = int64(n)
	case float64:
		if n == float64(int64(n)) {
			retry = int64(n)
		}
	}
	return max(retry, 1)
}

func up(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
}

func bad(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBad, Message: message}
}

func forbidden(body map[string]any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: body}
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
	for i := 0; i < len(v); i++ {
		if c := v[i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			v = ""
			break
		}
	}
	return &v
}

type bodyRejection struct {
	status  int
	message string
}

func (b *bodyRejection) Error() string { return b.message }

func decodeBody(r *http.Request, v any, opts serdejson.UnmarshalOptions) error {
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
		return &bodyRejection{status: http.StatusUnprocessableEntity, message: "Failed to deserialize the JSON body into the target type: " + strings.TrimPrefix(err.Error(), "serdejson: ")}
	}
	return nil
}

func decodeOptional(r *http.Request, v any) error {
	if len(r.Header.Values("Content-Type")) == 0 {
		return nil
	}
	return decodeBody(r, v, serdejson.UnmarshalOptions{})
}
