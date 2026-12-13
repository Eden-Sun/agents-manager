package httpx

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func WriteErr(w http.ResponseWriter, err error, name string) {
	if axumjson.WriteRefused(w, err) {
		return
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		lc = &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	WriteLc(w, lc, name)
}

func WriteLc(w http.ResponseWriter, e *ports.LcError, name string) {
	switch e.Kind {
	case ports.LcNotFound:
		SerdeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": e.Message}, name)
	case ports.LcBad:
		SerdeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": e.Message}, name)
	case ports.LcUpstream:
		SerdeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": e.Error()}, name)
	case ports.LcUnavailable:
		retry := int64(10)
		if n, ok := e.Body["retry_after_secs"].(int64); ok {
			retry = max(n, 1)
		}
		w.Header().Set("Retry-After", strconv.FormatInt(retry, 10))
		SerdeJSON(w, http.StatusServiceUnavailable, e.Body, name)
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
		SerdeJSON(w, e.HTTPStatus(), e.Body, name)
	default:
		SerdeJSON(w, e.HTTPStatus(), e.Body, name)
	}
}
