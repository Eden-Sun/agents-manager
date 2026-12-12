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

const maxRejectionBytes = 64 << 10

func rejectionJSON(message string) map[string]any {
	if len(message) > maxRejectionBytes {
		message = ""
	}
	return map[string]any{"error": "bad_request", "message": message}
}

func writeRejection(w http.ResponseWriter, r *http.Request, rej axumjson.Rejection) {
	if strings.HasPrefix(r.URL.Path, "/api/") && rej.Status != http.StatusRequestEntityTooLarge {
		writeJSON(w, rej.Status, rejectionJSON(rej.Message))
		return
	}
	writeText(w, rej.Status, rej.Message)
}

func decoded(w http.ResponseWriter, r *http.Request, rej axumjson.Rejection, err error) bool {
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

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	rej, err := axumjson.Read(r, dst)
	return decoded(w, r, rej, err)
}

func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	rej, err := axumjson.ReadOptional(r, dst)
	return decoded(w, r, rej, err)
}

func decodeForm(w http.ResponseWriter, r *http.Request, params ...axumjson.Param) bool {
	rej, err := axumjson.DecodeForm(r, params...)
	return decoded(w, r, rej, err)
}

func queryParams(r *http.Request, params ...axumjson.Param) error {
	if rej := axumjson.DecodeQuery(r, params...); rej.Status != 0 {
		return &bodyRejection{status: rej.Status, message: rej.Message}
	}
	return nil
}

func decodeQuery(w http.ResponseWriter, r *http.Request, params ...axumjson.Param) bool {
	if rej := axumjson.DecodeQuery(r, params...); rej.Status != 0 {
		writeRejection(w, r, rej)
		return false
	}
	return true
}
