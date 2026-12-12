package hostchain

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/updatechain"
)

type installIn struct {
	_             struct{} `serde:"InstallIn"`
	Host          string   `json:"host"`
	Kind          string   `json:"kind"`
	TargetVersion string   `json:"target_version"`
}

type chainBody struct {
	_        struct{}    `serde:"ChainIn"`
	Installs []installIn `json:"installs" serde:"default"`
}

func postUpdateChain(rt *Runtime, r *http.Request) (int, any, error) {
	var body chainBody
	if err := axumjson.Body(r, &body); err != nil {
		return 0, nil, err
	}
	if err := cliupdate.RefuseBotCaller(r.Header); err != nil {
		return 0, nil, err
	}
	if err := requireUser(r); err != nil {
		return 0, nil, err
	}
	installs := make([]updatechain.InstallIn, len(body.Installs))
	for i, in := range body.Installs {
		installs[i] = updatechain.InstallIn{Host: in.Host, Kind: in.Kind, TargetVersion: in.TargetVersion}
	}
	out, err := rt.Chains.Start(r.Context(), r.Header, installs)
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
