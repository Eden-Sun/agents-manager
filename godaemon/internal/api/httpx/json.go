package httpx

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func SerdeJSON(w http.ResponseWriter, status int, v any, name string) {
	raw, err := serdejson.Marshal(v)
	Marshaled(w, status, raw, err, name+" 回應序列化失敗")
}

func SortedJSON(w http.ResponseWriter, status int, v any, failMsg string) {
	raw, err := serdejson.MarshalSorted(v)
	Marshaled(w, status, raw, err, failMsg)
}

func Marshaled(w http.ResponseWriter, status int, raw []byte, err error, failMsg string) {
	if err != nil {
		slog.Warn(failMsg, "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func EncodeJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
}
