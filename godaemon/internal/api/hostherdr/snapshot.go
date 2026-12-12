package hostherdr

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func init() {
	deps.RouteGroup("/api/integration-updates", group, deps.UserAndBot,
		serve(integrationWired, getIntegrationUpdates))
}

func getIntegrationUpdates(rt *Runtime, _ *http.Request) (int, any, error) {
	return http.StatusOK, map[string]any{"hosts": rt.Integration.Snapshot()}, nil
}
