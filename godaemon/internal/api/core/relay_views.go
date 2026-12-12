package core

import (
	"net/http"
	"reflect"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func relayViewsWired(rt *Runtime) bool {
	for _, port := range []any{rt.Policy, rt.Cluster, rt.Sessions, rt.Reconcile, rt.Followups} {
		if port == nil {
			return false
		}
		v := reflect.ValueOf(port)
		if k := v.Kind(); (k == reflect.Ptr || k == reflect.Map || k == reflect.Func || k == reflect.Chan || k == reflect.Interface || k == reflect.Slice) && v.IsNil() {
			return false
		}
	}
	return true
}

func relayViews(h func(http.ResponseWriter, *http.Request, *Runtime)) func(http.ResponseWriter, *http.Request, *Runtime) {
	return func(w http.ResponseWriter, r *http.Request, rt *Runtime) {
		if !relayViewsWired(rt) {
			deps.Proxy(w, r)
			return
		}
		h(w, r, rt)
	}
}
