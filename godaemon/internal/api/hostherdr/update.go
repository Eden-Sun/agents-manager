package hostherdr

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

type herdrUpdateIn struct {
	_             struct{} `serde:"HerdrUpdateIn"`
	TargetVersion *string  `json:"target_version"`
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/herdr-update", group, deps.UserAndBot,
		serve(func(rt *Runtime) bool {
			return rt.Upgrade != nil && (rt.UpgradeGaps == nil || len(rt.UpgradeGaps()) == 0)
		}, postHerdrUpdate))
}

func postHerdrUpdate(rt *Runtime, r *http.Request) (int, any, error) {
	var in herdrUpdateIn
	if err := axumjson.OptionalBody(r, &in); err != nil {
		return 0, nil, err
	}
	if err := uiOnly(r, "herdr 更新會中斷所有 bot，只給使用者在 UI 上按"); err != nil {
		return 0, nil, err
	}
	if isWindows {
		return 0, nil, windowsUnsupported("herdr update")
	}
	out, err := rt.Upgrade.Start(r.Context(), r.PathValue("name"), in.TargetVersion)
	if err != nil {
		return 0, nil, err
	}
	return http.StatusAccepted, out, nil
}
