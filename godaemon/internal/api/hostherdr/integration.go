package hostherdr

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

type herdrIntegrationIn struct {
	_    struct{} `serde:"InstallIn"`
	Name string   `json:"name" serde:"default"`
}

func init() {
	deps.RouteGroup("/api/integration-updates", group, deps.UserAndBot,
		serve(func(rt *Runtime) bool { return rt.Integration != nil }, getIntegrationUpdates))
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/herdr-integration", group, deps.UserAndBot,
		serve(func(rt *Runtime) bool { return rt.Integration != nil }, postHerdrIntegration))
}

func getIntegrationUpdates(rt *Runtime, _ *http.Request) (int, any, error) {
	return http.StatusOK, rt.Integration.StatusJSON(), nil
}

func postHerdrIntegration(rt *Runtime, r *http.Request) (int, any, error) {
	var in herdrIntegrationIn
	if err := axumjson.OptionalBody(r, &in); err != nil {
		return 0, nil, err
	}
	if err := uiOnly(r, "herdr integration 更新會改那台的 agent 設定，只給使用者在設定頁按"); err != nil {
		return 0, nil, err
	}
	out, err := rt.Integration.Install(r.Context(), r.PathValue("name"), in.Name)
	if err != nil {
		return 0, nil, err
	}
	return http.StatusOK, out, nil
}
