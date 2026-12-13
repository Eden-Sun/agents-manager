package axumbody

import (
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const maxRejectionBytes = 64 << 10

func WriteText(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text))
}

func RejectionJSON(message string) map[string]any {
	if len(message) > maxRejectionBytes {
		message = ""
	}
	return map[string]any{"error": "bad_request", "message": message}
}

func WriteRejection(w http.ResponseWriter, r *http.Request, rej axumjson.Rejection) {
	if !strings.HasPrefix(r.URL.Path, "/api/") || rej.Status == http.StatusRequestEntityTooLarge {
		WriteText(w, rej.Status, rej.Message)
		return
	}
	raw, err := serdejson.Marshal(RejectionJSON(rej.Message))
	if err != nil {
		slog.Warn("拒收回應序列化失敗", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(rej.Status)
	_, _ = w.Write(raw)
}

const unreadableMessage = "Failed to buffer the request body: error reading a body from connection"

func Unreadable(w http.ResponseWriter, r *http.Request) {
	if d := deps.Current(); d != nil && d.Live {
		WriteRejection(w, r, axumjson.Rejection{Status: http.StatusBadRequest, Message: unreadableMessage})
		return
	}
	deps.Proxy(w, r)
}

func Decoded(w http.ResponseWriter, r *http.Request, rej axumjson.Rejection, err error) bool {
	if err != nil {
		Unreadable(w, r)
		return false
	}
	if rej.Status != 0 {
		WriteRejection(w, r, rej)
		return false
	}
	return true
}

func Read(w http.ResponseWriter, r *http.Request, dst any) bool {
	rej, err := axumjson.Read(r, dst)
	return Decoded(w, r, rej, err)
}

func ReadOptional(w http.ResponseWriter, r *http.Request, dst any) bool {
	rej, err := axumjson.ReadOptional(r, dst)
	return Decoded(w, r, rej, err)
}

func Query(w http.ResponseWriter, r *http.Request, params ...axumjson.Param) bool {
	return Decoded(w, r, axumjson.DecodeQuery(r, params...), nil)
}

func Path(w http.ResponseWriter, r *http.Request, names ...string) bool {
	for _, name := range names {
		if !utf8.ValidString(r.PathValue(name)) {
			WriteRejection(w, r, axumjson.Rejection{Status: http.StatusBadRequest, Message: "Invalid URL: Invalid UTF-8 in `" + name + "`"})
			return false
		}
	}
	return true
}
