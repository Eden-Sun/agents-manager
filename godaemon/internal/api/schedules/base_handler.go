package schedules

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
)

func init() {
	deps.RouteGroup("/api/bots/{id}/base-snapshot", group, deps.UserAndBot, http.HandlerFunc(getBaseSnapshot))
	deps.RouteWrite(http.MethodPut, "/api/bots/{id}/base-snapshot", group, deps.UserAndBot, http.HandlerFunc(lockBaseSnapshot))
	deps.RouteWrite(http.MethodDelete, "/api/bots/{id}/base-snapshot", group, deps.UserAndBot, http.HandlerFunc(clearBaseSnapshot))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/base-snapshot/build", group, deps.UserAndBot, http.HandlerFunc(buildBaseSnapshot))
}

func baseService(w http.ResponseWriter, r *http.Request) (*schedules.BaseService, bool) {
	wired := current.Load()
	if deps.Current() == nil || wired == nil || wired.base == nil {
		deps.Proxy(w, r)
		return nil, false
	}
	return wired.base, true
}

func lockedBy(r *http.Request) string {
	if p, ok := auth.FromContext(r.Context()); ok && p.Kind == auth.Bot {
		return p.BotID
	}
	return "user"
}

func reply(w http.ResponseWriter, status int, v map[string]any, e *apierr.Error) {
	if e != nil {
		e.Write(w)
		return
	}
	apierr.JSON(w, status, v)
}

func getBaseSnapshot(w http.ResponseWriter, r *http.Request) {
	if b, ok := baseService(w, r); ok {
		v, e := b.Status(r.Context(), r.PathValue("id"))
		reply(w, http.StatusOK, v, e)
	}
}

func lockBaseSnapshot(w http.ResponseWriter, r *http.Request) {
	if b, ok := baseService(w, r); ok {
		v, e := b.Lock(context.WithoutCancel(r.Context()), r.PathValue("id"), lockedBy(r))
		reply(w, http.StatusOK, v, e)
	}
}

func clearBaseSnapshot(w http.ResponseWriter, r *http.Request) {
	if b, ok := baseService(w, r); ok {
		v, e := b.Clear(r.Context(), r.PathValue("id"))
		reply(w, http.StatusOK, v, e)
	}
}

func buildBaseSnapshot(w http.ResponseWriter, r *http.Request) {
	if b, ok := baseService(w, r); ok {
		v, e := b.Build(r.Context(), r.PathValue("id"))
		reply(w, http.StatusAccepted, v, e)
	}
}
