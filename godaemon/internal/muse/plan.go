package muse

import "strings"

var planAllowedModels = map[string][]string{
	"Muse Code Everyday Usage": {"muse-ember-1.1"},
}

func normalizePlanModelID(model string) string {
	m := strings.TrimSpace(model)
	if cut, _, _ := strings.Cut(m, "["); cut != m {
		m = strings.TrimSpace(cut)
	}
	return asciiLower(m)
}

func RestrictedPlan(plan string) bool {
	_, ok := planAllowedModels[strings.TrimSpace(plan)]
	return ok
}

func PlanAllowsModel(plan, model string) bool {
	allowed, restricted := planAllowedModels[strings.TrimSpace(plan)]
	if !restricted {
		return true
	}
	m := normalizePlanModelID(model)
	if m == "" {
		return true
	}
	for _, a := range allowed {
		if m == a {
			return true
		}
	}
	return false
}

func PlanBlockedMessage(plan, model string) string {
	return "拒絕：目前方案（" + strings.TrimSpace(plan) + "）不能用 " + strings.TrimSpace(model)
}

func PlanBlockedDefaultMessage(plan, model string) string {
	return "拒絕：目前方案（" + strings.TrimSpace(plan) + "）不能用預設模型 " + strings.TrimSpace(model) + "，請先選一個可用的模型"
}

func DefaultModelOf(list any) string {
	root, _ := list.(map[string]any)
	if root == nil {
		return ""
	}
	var rows []map[string]any
	switch v := root["models"].(type) {
	case []map[string]any:
		rows = v
	case []any:
		for _, r := range v {
			if rm, ok := r.(map[string]any); ok {
				rows = append(rows, rm)
			}
		}
	}
	for _, row := range rows {
		if def, _ := row["is_default"].(bool); !def {
			continue
		}
		if id, _ := row["id"].(string); strings.TrimSpace(id) != "" {
			return id
		}
	}
	return ""
}
