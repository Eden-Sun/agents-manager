package preview

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func writeErr(w http.ResponseWriter, err error) {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		lc = &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	status, body := LcResponse(lc)
	if lc.Kind == ports.LcUnavailable {
		w.Header().Set("Retry-After", strconv.FormatInt(retryAfter(lc.Body), 10))
	}
	apierr.JSON(w, status, body)
}

func LcResponse(e *ports.LcError) (int, map[string]any) {
	switch e.Kind {
	case ports.LcNotFound:
		return http.StatusNotFound, map[string]any{"error": "not_found", "what": e.Message}
	case ports.LcBad:
		return http.StatusBadRequest, map[string]any{"error": "bad_request", "message": e.Message}
	case ports.LcUpstream:
		return http.StatusBadGateway, map[string]any{"error": "upstream", "message": e.Error()}
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
		return e.HTTPStatus(), nonNil(e.Body)
	default:
		return e.HTTPStatus(), nonNil(e.Body)
	}
}

func retryAfter(body map[string]any) int64 {
	n := int64(10)
	switch v := body["retry_after_secs"].(type) {
	case int64:
		n = v
	case int:
		n = int64(v)
	case float64:
		if v == float64(int64(v)) {
			n = int64(v)
		}
	}
	if n < 1 {
		n = 1
	}
	return n
}

func nonNil(b map[string]any) map[string]any {
	if b == nil {
		return map[string]any{}
	}
	return b
}
