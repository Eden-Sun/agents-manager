package miscreads

import (
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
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

func plainQuery(r *http.Request) map[string]string {
	return axumjson.QueryMap(r.URL.RawQuery)
}

func flag(v string) bool {
	switch strings.TrimSpace(v) {
	case "1", "true", "yes":
		return true
	}
	return false
}
