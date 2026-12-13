package outbox

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	outboxremote "github.com/Eden-Sun/agents-manager/godaemon/internal/outbox/remote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const localHost = "local"

var (
	remoteMu  sync.RWMutex
	remoteEnv outboxremote.Env
)

func ConfigureRemote(env outboxremote.Env) {
	remoteMu.Lock()
	defer remoteMu.Unlock()
	remoteEnv = env
}

func ResetRemote() {
	ConfigureRemote(nil)
}

func currentRemote() outboxremote.Env {
	remoteMu.RLock()
	defer remoteMu.RUnlock()
	return remoteEnv
}

type place struct {
	host, path, cwd string
}

func lookupPlace(d deps.Deps, r *http.Request, botID string) (place, bool) {
	var p place
	err := d.DB.QueryRowContext(r.Context(),
		`SELECT p.host, p.path, COALESCE(b.cwd, '') FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?`,
		botID).Scan(db.StrictDests(&p.host, &p.path, &p.cwd)...)
	if err != nil || p.host != localHost {
		return place{}, false
	}
	return p, true
}

func lookupPlaceAny(d deps.Deps, r *http.Request, botID string) (place, bool) {
	var p place
	err := d.DB.QueryRowContext(r.Context(),
		`SELECT p.host, p.path, COALESCE(b.cwd, '') FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ? AND b.deleted_at IS NULL AND p.deleted_at IS NULL`,
		botID).Scan(db.StrictDests(&p.host, &p.path, &p.cwd)...)
	if err != nil {
		return place{}, false
	}
	return p, true
}

func inlineRequested(r *http.Request) bool {
	inlineQ := ""
	for _, pair := range axumjson.ParsePairs(r.URL.RawQuery) {
		if pair[0] == "inline" {
			inlineQ = pair[1]
		}
	}
	return inlineQ == "1" || inlineQ == "true"
}

func writeRemoteErr(w http.ResponseWriter, err error) {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		apierr.JSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": err.Error()})
		return
	}
	status := lc.HTTPStatus()
	body := lc.Body
	switch lc.Kind {
	case ports.LcNotFound:
		if body == nil {
			body = map[string]any{"error": "not_found", "what": lc.Message}
		}
	case ports.LcBad:
		if body == nil {
			body = map[string]any{"error": "bad_request", "message": lc.Message}
		}
	case ports.LcUpstream:
		if body == nil {
			body = map[string]any{"error": "upstream", "message": lc.Message}
		}
	case ports.LcUnavailable:
		if v, ok := body["retry_after_secs"]; ok {
			switch n := v.(type) {
			case int:
				w.Header().Set("Retry-After", strconv.Itoa(max(n, 1)))
			case int64:
				w.Header().Set("Retry-After", strconv.FormatInt(max(n, 1), 10))
			}
		}
	case ports.LcNotFoundValue, ports.LcConflict, ports.LcBadValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUncommitted:
	}
	if body == nil {
		body = map[string]any{}
	}
	apierr.JSON(w, status, body)
}

func hasRows(d deps.Deps, r *http.Request, query, botID string) (bool, bool) {
	var found bool
	if err := d.DB.QueryRowContext(r.Context(), query, botID).Scan(db.StrictDests(&found)...); err != nil {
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
	if env := currentRemote(); env != nil {
		p, found := lookupPlaceAny(d, r, id)
		if !found || p.host != localHost {
			if found {
				if agy, ok := hasRows(d, r, `SELECT EXISTS(SELECT 1 FROM agy_images WHERE bot_id = ?)`, id); !ok || agy {
					return false
				}
			}
			body, handled, err := outboxremote.ListFor(r.Context(), env, id, uint64(time.Now().Unix()))
			if err != nil {
				writeRemoteErr(w, err)
				return true
			}
			if !handled {
				return false
			}
			apierr.JSON(w, http.StatusOK, body)
			return true
		}
	}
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
	if env := currentRemote(); env != nil {
		p, found := lookupPlaceAny(d, r, id)
		if !found || p.host != localHost {
			if !ok {
				writeRemoteErr(w, outboxremote.Invalid())
				return true
			}
			if isAgyPath(requested) {
				return false
			}
			target, err := outboxremote.ResolveTarget(r.Context(), env, id)
			if err != nil {
				writeRemoteErr(w, err)
				return true
			}
			dl, err := outboxremote.File(r.Context(), target, requested, inlineRequested(r))
			if err != nil {
				writeRemoteErr(w, err)
				return true
			}
			_ = dl.Write(w)
			return true
		}
	}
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
	inline := inlineRequested(r) && outbox.IsInlineAllowed(name)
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
	d := *deps.Current()
	id := r.PathValue("id")
	requested, ok := single(r, "path")
	if env := currentRemote(); env != nil {
		p, found := lookupPlaceAny(d, r, id)
		if !found || p.host != localHost {
			if !ok {
				writeRemoteErr(w, outboxremote.Invalid())
				return true
			}
			if isAgyPath(requested) {
				return false
			}
			target, err := outboxremote.ResolveTarget(r.Context(), env, id)
			if err != nil {
				writeRemoteErr(w, err)
				return true
			}
			if err := outboxremote.Delete(r.Context(), target, requested); err != nil {
				writeRemoteErr(w, err)
				return true
			}
			w.WriteHeader(http.StatusNoContent)
			return true
		}
	}
	if !outbox.DeleteSupported() {
		return false
	}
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
	if env := currentRemote(); env != nil {
		p, found := lookupPlaceAny(d, r, id)
		if !found || p.host != localHost {
			if !found {
				apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "bot"})
				return true
			}
			apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "image"})
			return true
		}
	}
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
	deps.RouteGroup(base+"/file", "outbox", deps.UserOnly, serve(needPath(file)))
	deps.RouteWrite(http.MethodDelete, base+"/file", "outbox", deps.UserOnly, serve(needPath(remove)))
	deps.RouteGroup("/api/bots/{id}/local-image", "outbox", deps.UserOnly, serve(needPath(image)))
}
