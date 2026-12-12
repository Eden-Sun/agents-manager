package core

import (
	"net/http"
	"reflect"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func relayViewsWired(rt *Runtime) bool {
	for _, port := range relayResolvePorts(rt) {
		if !portWired(port) {
			return false
		}
	}
	return true
}

func portWired(port any) bool {
	if port == nil {
		return false
	}
	v := reflect.ValueOf(port)
	k := v.Kind()
	return !((k == reflect.Ptr || k == reflect.Map || k == reflect.Func || k == reflect.Chan || k == reflect.Interface || k == reflect.Slice) && v.IsNil())
}

func routeGap(route string, parts ...any) string {
	for _, part := range parts {
		if g, ok := part.(interface{ RouteGap(route string) string }); ok {
			if why := g.RouteGap(route); why != "" {
				return why
			}
		}
	}
	return ""
}

func relayResolvePorts(rt *Runtime) []any {
	return []any{rt.Policy, rt.Cluster, rt.Sessions, rt.Reconcile, rt.Followups}
}

func relayRequestsPorts(rt *Runtime) []any { return []any{rt.Followups} }

func relayViews(needs func(*Runtime) []any, h func(http.ResponseWriter, *http.Request, *Runtime)) func(http.ResponseWriter, *http.Request, *Runtime) {
	return func(w http.ResponseWriter, r *http.Request, rt *Runtime) {
		if !relayViewsWired(rt) || routeGap(r.URL.Path, needs(rt)...) != "" {
			deps.Proxy(w, r)
			return
		}
		h(w, r, rt)
	}
}
