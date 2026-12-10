package server

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

const indexFile = "index.html"

type health struct {
	OK   bool   `json:"ok"`
	Impl string `json:"impl"`
}

func New(web fs.FS, upstream http.Handler) http.Handler {
	return front(routes.Handler(webOrUpstream(web, upstream)), upstream)
}

func Isolated(web fs.FS, reject http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	mux.Handle("/", webOrUpstream(web, reject))
	return front(mux, reject)
}

func front(h, upstream http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hyperAcceptsTarget(r.RequestURI) {
			w.Header().Set("Connection", "close")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if internalPath(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		if muxWouldRedirect(r.URL.EscapedPath()) {
			upstream.ServeHTTP(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func muxWouldRedirect(p string) bool {
	if !strings.HasPrefix(p, "/") {
		return false
	}
	clean := path.Clean(p)
	if clean != "/" && strings.HasSuffix(p, "/") {
		clean += "/"
	}
	return clean != p
}

func internalPath(p string) bool {
	c := path.Clean("/" + p)
	return c == "/internal" || strings.HasPrefix(c, "/internal/")
}

func webOrUpstream(web fs.FS, upstream http.Handler) http.Handler {
	root := webHandler(web)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			upstream.ServeHTTP(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			root.ServeHTTP(w, r)
			return
		}
		if fs.ValidPath(name) {
			if info, err := fs.Stat(web, name); err == nil && !info.IsDir() {
				root.ServeHTTP(w, r)
				return
			}
		}
		upstream.ServeHTTP(w, r)
	})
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
