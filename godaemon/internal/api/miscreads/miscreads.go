package miscreads

import (
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	group     = "misc-reads"
	localHost = "local"
)

func init() {
	deps.RouteGroup("/api/models", group, deps.UserAndBot, http.HandlerFunc(models))
	deps.RouteGroup("/api/judge/settings", group, deps.UserAndProxiedBot, serve(judgeSettings))
	deps.RouteGroup("/api/judge/shadow", group, deps.UserAndProxiedBot, serve(judgeShadow))
	deps.RouteGroup("/api/mem", group, deps.UserOnly, serve(memSnapshot))
	deps.RouteGroup("/api/mem/processes", group, deps.UserOnly, http.HandlerFunc(memProcesses))
	deps.RouteGroup("/api/push/vapid-key", group, deps.UserOnly, http.HandlerFunc(vapidKey))
	deps.RouteGroup("/api/push/subscriptions", group, deps.UserOnly, http.HandlerFunc(subscriptions))
	deps.RouteGroup("/api/push/settings", group, deps.UserOnly, http.HandlerFunc(pushSettings))
}

func plainQuery(r *http.Request) (map[string]string, bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, false
	}
	out := make(map[string]string, len(values))
	for k, v := range values {
		if len(v) != 1 || !utf8.ValidString(k) || !utf8.ValidString(v[0]) {
			return nil, false
		}
		out[k] = v[0]
	}
	return out, true
}

func flag(v string) bool {
	switch strings.TrimSpace(v) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func reply(w http.ResponseWriter, r *http.Request, status int, v any) {
	body, err := serdejson.MarshalSorted(v)
	if err != nil {
		deps.Proxy(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
