package meetingapi

import (
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting"
)

var current atomic.Pointer[meeting.Service]

func Configure(s *meeting.Service) { current.Store(s) }

func init() {
	const group = "ai-text"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current.Load().ServeHTTP(w, r)
	})
	deps.RouteGroup("/api/meeting", group, deps.UserOnly, handler)
	deps.RouteGroup("/api/meeting/captions", group, deps.UserOnly, handler)
	for _, path := range []string{
		"/api/bots/{id}/meeting/briefing",
		"/api/bots/{id}/meeting",
		"/api/meeting/gates",
		"/api/meeting/limit",
		"/api/meeting/leave",
		"/api/meeting/wishes/handled",
	} {
		deps.RouteWrite(http.MethodPost, path, group, deps.UserOnly, handler)
	}
}
