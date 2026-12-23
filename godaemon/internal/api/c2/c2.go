package c2

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

var capabilityList = []string{"resume_native_start", "herdr_maintenance", "service_principals", "swap_restart_window"}

const modelModeMessage = "全域模型用法模式已廢棄，不再生效。"

func init() {
	deps.Route("/api/capabilities", deps.UserAndBot|deps.LiveService, http.HandlerFunc(capabilities))
	deps.Route("/api/model-mode", deps.UserOnly, http.HandlerFunc(modelMode))
}

func capabilities(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"capabilities": capabilityList})
}

func modelMode(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"deprecated": true, "effective": false, "message": modelModeMessage})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	httpx.EncodeJSON(w, status, v)
}
