package hostchain

import (
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func serve(ready func(*Runtime) bool, h func(rt *Runtime, r *http.Request) (int, any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if !ready(rt) {
			deps.Proxy(w, r)
			return
		}
		status, out, err := h(rt, r)
		if errors.Is(err, axumjson.ErrBodyUnread) {
			axumbody.Unreadable(w, r)
			return
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, status, out)
	})
}

func requireUser(r *http.Request) error {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		return forbidden("principal_unknown")
	}
	if p.Kind != auth.User {
		return forbidden("user_only")
	}
	return nil
}

func forbidden(reason string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": reason}}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	httpx.SerdeJSON(w, status, v, "hostchain")
}

func writeErr(w http.ResponseWriter, err error) {
	httpx.WriteErr(w, err, "hostchain")
}
