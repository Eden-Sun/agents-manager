package deps

import (
	"bytes"
	"encoding/json"
	"net/http"
)

func live() bool {
	d := current.Load()
	return d != nil && d.Live
}

func Fail(w http.ResponseWriter, r *http.Request, err error) {
	if !live() || err == nil {
		Proxy(w, r)
		return
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]string{"error": "upstream", "message": err.Error()})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadGateway)
	_, _ = w.Write(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
}

func NotWired(w http.ResponseWriter, r *http.Request) {
	if !live() {
		Proxy(w, r)
		return
	}
	liveChildNotWired(w, r)
}

func NotReady(w http.ResponseWriter, r *http.Request) {
	if !live() {
		Proxy(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", "2")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"error":"not_ready"}`))
}
