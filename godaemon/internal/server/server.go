package server

import (
	"encoding/json"
	"io/fs"
	"net/http"
)

const indexFile = "index.html"

type health struct {
	OK   bool   `json:"ok"`
	Impl string `json:"impl"`
}

func New(web fs.FS) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	mux.Handle("GET /", webHandler(web))
	return mux
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	body, err := json.Marshal(health{OK: true, Impl: "go"})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func webHandler(web fs.FS) http.Handler {
	files := http.FileServerFS(web)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := fs.Stat(web, indexFile); err != nil {
			http.Error(w, "web/dist 尚未建置：先 bun run build，再把 web/dist 複製到 godaemon/internal/webui/dist", http.StatusServiceUnavailable)
			return
		}
		files.ServeHTTP(w, r)
	})
}
