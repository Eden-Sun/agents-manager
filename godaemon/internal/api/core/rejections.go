package core

import (
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func writeText(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text))
}

func writeRejection(w http.ResponseWriter, r *http.Request, rej axumjson.Rejection) {
	if strings.HasPrefix(r.URL.Path, "/api/") && rej.Status != http.StatusRequestEntityTooLarge {
		writeJSON(w, rej.Status, map[string]any{"error": "bad_request", "message": rej.Message})
		return
	}
	writeText(w, rej.Status, rej.Message)
}

func rejectJSON(w http.ResponseWriter, r *http.Request) {
	rej, exact := axumjson.RejectJSON(r)
	if !exact {
		deps.Proxy(w, r)
		return
	}
	writeRejection(w, r, rej)
}

func decodeForm(w http.ResponseWriter, r *http.Request, params ...axumjson.Param) bool {
	rej, err := axumjson.DecodeForm(r, params...)
	if err != nil {
		deps.Proxy(w, r)
		return false
	}
	if rej.Status != 0 {
		writeRejection(w, r, rej)
		return false
	}
	return true
}

func decodeQuery(w http.ResponseWriter, r *http.Request, params ...axumjson.Param) bool {
	if rej := axumjson.DecodeQuery(r, params...); rej.Status != 0 {
		writeRejection(w, r, rej)
		return false
	}
	return true
}

func optionalBody(r *http.Request, fields map[string]axumjson.Field) bool {
	return len(r.Header.Values("Content-Type")) == 0 || axumjson.Decode(r, fields)
}
