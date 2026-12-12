package outbox

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
)

const localHost = "local"

type place struct {
	host, path, cwd string
}

func lookupPlace(d deps.Deps, r *http.Request, botID string) (place, bool) {
	var p place
	err := d.DB.QueryRowContext(r.Context(),
		`SELECT p.host, p.path, COALESCE(b.cwd, '') FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?`,
		botID).Scan(&p.host, &p.path, &p.cwd)
	if err != nil || p.host != localHost {
		return place{}, false
	}
	return p, true
}

func hasRows(d deps.Deps, r *http.Request, query, botID string) (bool, bool) {
	var found bool
	if err := d.DB.QueryRowContext(r.Context(), query, botID).Scan(&found); err != nil {
		return false, false
	}
	return found, true
}

func single(r *http.Request, key string) (string, bool) {
	v := r.URL.Query()[key]
	if len(v) != 1 {
		return "", false
	}
	return v[0], true
}

func isAgyPath(requested string) bool {
	return strings.Contains(requested, "agy-images")
}

func list(w http.ResponseWriter, r *http.Request) bool {
	d := *deps.Current()
	id := r.PathValue("id")
	if _, ok := lookupPlace(d, r, id); !ok {
		return false
	}
	if shared, ok := hasRows(d, r, `SELECT EXISTS(SELECT 1 FROM shared_bots WHERE bot_id = ?)`, id); !ok || shared {
		return false
	}
	if agy, ok := hasRows(d, r, `SELECT EXISTS(SELECT 1 FROM agy_images WHERE bot_id = ?)`, id); !ok || agy {
		return false
	}
	l, ok := outbox.ListLocal(d.DataDir, id, time.Now().Unix())
	if !ok {
		return false
	}
	apierr.JSON(w, http.StatusOK, map[string]any{"dir": l.Dir, "ttl_secs": outbox.TTLSecs, "files": l.Files})
	return true
}

func file(w http.ResponseWriter, r *http.Request) bool {
	d := *deps.Current()
	id := r.PathValue("id")
	requested, ok := single(r, "path")
	if !ok || isAgyPath(requested) {
		return false
	}
	if _, ok := lookupPlace(d, r, id); !ok {
		return false
	}
	f, name, ok := outbox.OpenDownload(d.DataDir, id, requested)
	if !ok {
		return false
	}
	defer f.Close()
	size, ok := outbox.DownloadSize(f)
	if !ok {
		return false
	}
	inlineQ := ""
	for _, pair := range axumjson.ParsePairs(r.URL.RawQuery) {
		if pair[0] == "inline" {
			inlineQ = pair[1]
		}
	}
	inline := (inlineQ == "1" || inlineQ == "true") && outbox.IsInlineAllowed(name)
	h := w.Header()
	h.Set("Content-Type", outbox.MimeOf(name))
	h.Set("Content-Disposition", outbox.ContentDisposition(name, inline))
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if inline {
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	}
	w.WriteHeader(http.StatusOK)
	if _, err := io.CopyN(w, f, size); err != nil {
		panic(http.ErrAbortHandler)
	}
	return true
}

func remove(w http.ResponseWriter, r *http.Request) bool {
	if !outbox.DeleteSupported() {
		return false
	}
	d := *deps.Current()
	id := r.PathValue("id")
	requested, ok := single(r, "path")
	if !ok || isAgyPath(requested) {
		return false
	}
	if _, ok := lookupPlace(d, r, id); !ok {
		return false
	}
	if !outbox.DeleteLocal(d.DataDir, id, requested) {
		return false
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}

func image(w http.ResponseWriter, r *http.Request) bool {
	d := *deps.Current()
	id := r.PathValue("id")
	requested, ok := single(r, "path")
	if !ok {
		return false
	}
	p, ok := lookupPlace(d, r, id)
	if !ok {
		return false
	}
	f, mime, ok := outbox.ResolveImage(p.path, strings.TrimSpace(p.cwd), requested)
	if !ok {
		return false
	}
	data, ok := outbox.ReadImage(f)
	f.Close()
	if !ok {
		return false
	}
	h := w.Header()
	h.Set("Content-Type", mime)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("Cache-Control", "private, no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
	return true
}

func serve(h func(http.ResponseWriter, *http.Request) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h(w, r) {
			deps.Proxy(w, r)
		}
	})
}

func init() {
	const base = "/api/bots/{id}/outbox"
	deps.RouteGroup(base, "outbox", deps.UserOnly, serve(list))
	deps.RouteGroup(base+"/file", "outbox", deps.UserOnly, serve(file))
	deps.RouteWrite(http.MethodDelete, base+"/file", "outbox", deps.UserOnly, serve(remove))
	deps.RouteGroup("/api/bots/{id}/local-image", "outbox", deps.UserOnly, serve(image))
}
