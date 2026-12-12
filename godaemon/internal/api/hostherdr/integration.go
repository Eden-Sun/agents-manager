package hostherdr

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

type herdrIntegrationIn struct {
	Name string `json:"name"`
}

func integrationWired(rt *Runtime) bool { return rt.Integration != nil }

func init() {
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/herdr-integration", group, deps.UserAndBot,
		serve(integrationWired, uiOnly("herdr integration 更新會改那台的 agent 設定，只給使用者在設定頁按", postHerdrIntegration)))
}

func postHerdrIntegration(rt *Runtime, r *http.Request) (int, any, error) {
	var in herdrIntegrationIn
	if err := decodeOptional(r, &in); err != nil {
		return 0, nil, err
	}
	out, err := rt.Integration.Install(r.Context(), r.PathValue("name"), in.Name)
	if err != nil {
		return 0, nil, err
	}
	return http.StatusOK, out, nil
}
