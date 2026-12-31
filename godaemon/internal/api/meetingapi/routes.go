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
	const upcoming = "/api/bots/{id}/meeting/upcoming"
	deps.RouteGroup(upcoming, group, deps.UserOnly, handler)
	deps.RouteWrite(http.MethodPut, upcoming, group, deps.UserAndBot, handler)
	deps.RouteWrite(http.MethodPut, upcoming+"/{meeting}", group, deps.UserOnly, handler)
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/meeting", group, deps.UserAndBot, handler)
	deps.RouteWrite(http.MethodPut, "/api/bots/{id}/meeting/slides", group, deps.UserAndBot, handler)
	const slides = "/api/meeting/staged-slides"
	deps.RouteGroup(slides, group, deps.UserOnly, handler)
	deps.RouteGroup(slides+"/file", group, deps.UserOnly, handler)
	deps.RouteWrite(http.MethodDelete, slides, group, deps.UserOnly, handler)
	for _, path := range []string{
		"/api/bots/{id}/meeting/prepare",
		"/api/meeting/gates",
		"/api/meeting/leave",
		"/api/meeting/slides",
		"/api/meeting/slides/pages/begin",
		"/api/meeting/slides/pages/finish",
		"/api/meeting/slides/pages/{n}",
		"/api/meeting/presentation",
		"/api/meeting/repeat",
	} {
		deps.RouteWrite(http.MethodPost, path, group, deps.UserOnly, handler)
	}
}
