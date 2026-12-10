package live

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

type ModelList interface {
	Get(key string) (map[string]any, bool)
}

func ModelDefaultEffort(models ModelList, host, identity, botModel, runtimeModel string) string {
	model := strings.TrimSpace(botModel)
	if model == "" {
		model = strings.TrimSpace(runtimeModel)
	}
	if model == "" {
		return ""
	}
	model = runaux.CanonicalModel("codex", model)
	list, ok := models.Get(runaux.CacheKey(host, "codex", &identity))
	if !ok {
		return ""
	}
	rows, _ := list["models"].([]any)
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		id, _ := row["id"].(string)
		if !strings.EqualFold(id, model) {
			continue
		}
		effort, _ := row["default_effort"].(string)
		effort = strings.ToLower(effort)
		if EffortMenuLabel(effort) == "" {
			return ""
		}
		return effort
	}
	return ""
}
