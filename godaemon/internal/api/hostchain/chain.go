package hostchain

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/updatechain"
)

type chainBody struct {
	Installs []updatechain.InstallIn `json:"installs" serde:"default"`
}

func postUpdateChain(rt *Runtime, r *http.Request) (int, any, error) {
	var body chainBody
	if err := decodeBody(r, &body); err != nil {
		return 0, nil, err
	}
	if err := cliupdate.RefuseBotCaller(r.Header); err != nil {
		return 0, nil, err
	}
	if err := requireUser(r); err != nil {
		return 0, nil, err
	}
	out, err := rt.Chains.Start(r.Context(), r.Header, body.Installs)
	if err != nil {
		return 0, nil, err
	}
	return http.StatusAccepted, out, nil
}

func postRestartIdle(rt *Runtime, r *http.Request) (int, any, error) {
	plan, err := rt.Bulk.Spawn(r.Context())
	if err != nil {
		return 0, nil, err
	}
	return http.StatusAccepted, plan, nil
}

func restartIdlePostOnly(w http.ResponseWriter, r *http.Request) {
	if current.Load() == nil {
		deps.Proxy(w, r)
		return
	}
	w.Header().Set("Allow", http.MethodPost)
	w.WriteHeader(http.StatusMethodNotAllowed)
}
