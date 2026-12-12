package deps

import (
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func init() {
	routes.SetMethodMismatchHook(handleMethodMismatch)
}

var rustOnly405Routes = [][2]string{
	{http.MethodPut, "/api/build/remote"},
}

func RustOnlyRoute(method, pattern string) bool {
	for _, e := range rustOnly405Routes {
		if e[0] == method && e[1] == pattern {
			return true
		}
	}
	return false
}

func serves405(entries []registeredRoute, method, pattern string) bool {
	if RustOnlyRoute(method, pattern) {
		return false
	}
	for _, e := range entries {
		if !servedByGo(e.method, pattern, e.group) {
			return false
		}
	}
	return true
}

func handleMethodMismatch(w http.ResponseWriter, r *http.Request, pattern string, methods []string) bool {
	d := current.Load()
	if d == nil || d.Upstream == nil {
		return false
	}
	entries := metaForPattern(pattern)
	if len(entries) == 0 {
		return false
	}
	method := lookupMethod(r.Method)
	if !serves405(entries, method, pattern) {
		d.Upstream.ServeHTTP(w, r)
		return true
	}
	access := accessFor(entries, method)
	child := wiredChildAuth()
	rule := childRuleFor(method, pattern)
	if forwardToRust(*d, access, r, child != nil && rule != childToRust) {
		d.Upstream.ServeHTTP(w, r)
		return true
	}
	whileReadable(d, w, r, func(d Deps) {
		rv := resolverFor(d, child)
		h := methodNotAllowed(rv, pattern, methods)
		if needsMethodAuth(pattern, access) {
			auth.Middleware(rv)(h).ServeHTTP(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
	return true
}

func accessFor(entries []registeredRoute, method string) Access {
	for _, e := range entries {
		if e.method == method {
			return e.access
		}
	}
	for _, e := range entries {
		if e.method == http.MethodGet {
			return e.access
		}
	}
	return entries[0].access
}

func needsMethodAuth(pattern string, a Access) bool {
	if a == SelfAuthenticated {
		return false
	}
	if pattern == "/api/session" || pattern == "/api/healthz" {
		return false
	}
	return strings.HasPrefix(pattern, "/api/")
}

func methodNotAllowed(rv auth.Resolver, pattern string, methods []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := auth.FromContext(r.Context()); ok {
			if rej := rv.AgmGate405(p, pattern); rej != nil {
				auth.WriteRejection(w, rej)
				return
			}
		}
		w.Header().Set("Allow", allowHeader(methods))
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
}

var methodOrder = []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

func allowHeader(methods []string) string {
	has := map[string]bool{}
	for _, m := range methods {
		has[m] = true
	}
	var out []string
	for _, m := range methodOrder {
		if m == http.MethodHead {
			if has[http.MethodGet] {
				out = append(out, m)
			}
			continue
		}
		if has[m] {
			out = append(out, m)
		}
	}
	return strings.Join(out, ",")
}
