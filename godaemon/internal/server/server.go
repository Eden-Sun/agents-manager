package server

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webui"
)

const indexFile = "index.html"

type health struct {
	OK   bool   `json:"ok"`
	Impl string `json:"impl"`
}

func New(web fs.FS, upstream http.Handler, ownWeb func(*http.Request) bool) http.Handler {
	upstream = deps.ProtectChildRoleReads(upstream)
	return front(routes.Handler(webOrUpstream(web, upstream, ownWeb, false)), upstream)
}

func Standalone(web fs.FS, fallback http.Handler, ownWeb func(*http.Request) bool) http.Handler {
	fallback = deps.ProtectChildRoleReads(fallback)
	return front(routes.Handler(webOrUpstream(web, fallback, ownWeb, true)), fallback)
}

func ProxyOnly(upstream http.Handler) http.Handler {
	upstream = deps.ProtectChildRoleReads(upstream)
	return front(upstream, upstream)
}

func Isolated(web fs.FS, reject http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	mux.Handle("/", webOrUpstream(web, reject, func(*http.Request) bool { return true }, true))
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

func webOrUpstream(web fs.FS, upstream http.Handler, ownWeb func(*http.Request) bool, standalone bool) http.Handler {
	root := webHandler(web)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		get := r.Method == http.MethodGet || r.Method == http.MethodHead
		if get && (isWeb(web, r.URL.Path) || standalone && isShellRoute(web, r.URL.Path)) && ownWeb(r) {
			root.ServeHTTP(w, r)
			return
		}
		if standalone && isAPIPath(r.URL.Path) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(apiRouteNotFoundBody))
			return
		}
		upstream.ServeHTTP(w, r)
	})
}

func cleanName(urlPath string) string {
	return strings.TrimPrefix(path.Clean("/"+urlPath), "/")
}

func isAPIPath(urlPath string) bool {
	first, _, _ := strings.Cut(cleanName(urlPath), "/")
	return first == "api" || first == "ws"
}

func isBridgePath(urlPath string) bool {
	switch first, _, _ := strings.Cut(cleanName(urlPath), "/"); first {
	case "hook", "internal", "relay", "build-slots":
		return true
	}
	return false
}

func isShellRoute(web fs.FS, urlPath string) bool {
	name := cleanName(urlPath)
	if !fs.ValidPath(name) || isAPIPath(urlPath) || isBridgePath(urlPath) {
		return false
	}
	info, err := fs.Stat(web, name)
	return err != nil || !info.IsDir()
}

func isWeb(web fs.FS, urlPath string) bool {
	name := cleanName(urlPath)
	if name == "" {
		return true
	}
	if !fs.ValidPath(name) {
		return false
	}
	info, err := fs.Stat(web, name)
	return err == nil && !info.IsDir()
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
	files := webui.NewFiles(web)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := fs.Stat(web, indexFile); err != nil {
			http.Error(w, "web/dist 尚未建置：先 bun run build，再把 web/dist 複製到 godaemon/internal/webui/dist", http.StatusServiceUnavailable)
			return
		}
		if name := cleanName(r.URL.Path); name == "" || !files.Serve(w, r, name) {
			files.Serve(w, r, indexFile)
		}
	})
}
