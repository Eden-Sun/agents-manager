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
	return "拒絕：目前方案（" + strings.TrimSpace(plan) + "）不能用 " + strings.TrimSpace(model) + usableModelHint(plan)
}

func PlanBlockedDefaultMessage(plan, model string) string {
	return "拒絕：目前方案（" + strings.TrimSpace(plan) + "）不能用預設模型 " + strings.TrimSpace(model) + "，請先選一個可用的模型" + usableModelHint(plan)
}

func usableModelHint(plan string) string {
	allowed, restricted := planAllowedModels[strings.TrimSpace(plan)]
	if !restricted || len(allowed) == 0 {
		return ""
	}
	return "；目前方案可用：" + allowed[0]
}

func PlanStartRefusal(plan string, ok bool, model, cachedDefault string) string {
	if !ok {
		return ""
	}
	if m := strings.TrimSpace(model); m != "" {
		if !PlanAllowsModel(plan, m) {
			return PlanBlockedMessage(plan, m)
		}
		return ""
	}
	def := strings.TrimSpace(cachedDefault)
	if def != "" && !PlanAllowsModel(plan, def) {
		return PlanBlockedDefaultMessage(plan, def)
	}
	return ""
}

func ModelArgsValues(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		switch {
		case a == "--model" || a == "-m":
			if i+1 < len(args) {
				out = append(out, args[i+1])
				i++
			}
		case strings.HasPrefix(a, "--model="):
			out = append(out, strings.TrimPrefix(a, "--model="))
		case strings.HasPrefix(a, "-m="):
			out = append(out, strings.TrimPrefix(a, "-m="))
		case strings.HasPrefix(a, "-m") && !strings.HasPrefix(a, "--") && len(a) > 2:
			out = append(out, a[2:])
		}
	}
	return out
}

func EffectiveModel(configured string, args []string) string {
	if m := strings.TrimSpace(configured); m != "" {
		return m
	}
	if overrides := ModelArgsValues(args); len(overrides) > 0 {
		return strings.TrimSpace(overrides[0])
	}
	return ""
}

func ArgsOverrideRefusal(plan, configured string, args []string) string {
	cfg := normalizePlanModelID(configured)
	for _, v := range ModelArgsValues(args) {
		if strings.TrimSpace(v) == "" {
			continue
		}
		if !PlanAllowsModel(plan, v) {
			return PlanBlockedMessage(plan, v)
		}
		if cfg != "" && normalizePlanModelID(v) != cfg {
			return "拒絕：args 的 --model（" + strings.TrimSpace(v) + "）與設定的模型（" + strings.TrimSpace(configured) + "）衝突"
		}
	}
	return ""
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
