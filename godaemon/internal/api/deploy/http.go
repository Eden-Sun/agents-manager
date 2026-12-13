package deploy

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	defaultRetryAfter = int64(10)
	maxRejectionBytes = 64 << 10
)

func writeRejection(w http.ResponseWriter, rej axumjson.Rejection) {
	if rej.Status == http.StatusRequestEntityTooLarge {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(rej.Status)
		_, _ = w.Write([]byte(rej.Message))
		return
	}
	message := rej.Message
	if len(message) > maxRejectionBytes {
		message = ""
	}
	writeJSON(w, rej.Status, map[string]any{"error": "bad_request", "message": message})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	httpx.SerdeJSON(w, status, v, "deploy")
}

func writeErr(w http.ResponseWriter, err error) {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		lc = &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	body := lc.Body
	switch lc.Kind {
	case ports.LcNotFound:
		body = map[string]any{"error": "not_found", "what": lc.Message}
	case ports.LcBad:
		body = map[string]any{"error": "bad_request", "message": lc.Message}
	case ports.LcUpstream:
		body = map[string]any{"error": "upstream", "message": lc.Error()}
	case ports.LcUnavailable:
		w.Header().Set("Retry-After", strconv.FormatInt(max(retryAfter(body), 1), 10))
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
	}
	if body == nil {
		body = map[string]any{}
	}
	writeJSON(w, lc.HTTPStatus(), body)
}

func retryAfter(body map[string]any) int64 {
	switch n := body["retry_after_secs"].(type) {
	case int64:
		return n
	case int:
		return int64(n)
	}
	return defaultRetryAfter
}
