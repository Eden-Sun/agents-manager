package pickrules

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TextHash(text string) string {
	if text == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func fieldPointers(f *config.ExecutorRuleFields) map[string]reflect.Value {
	v := reflect.ValueOf(f).Elem()
	return map[string]reflect.Value{
		"use": v.FieldByName("Use"), "reserve_pct": v.FieldByName("ReservePct"), "near_reset": v.FieldByName("NearReset"),
		"deny_models": v.FieldByName("DenyModels"), "prefer_model": v.FieldByName("PreferModel"), "small_tasks_only": v.FieldByName("SmallTasksOnly"),
	}
}

func EditedFields(before, after config.ExecutorRuleFields, already []string) []string {
	a, b := fieldPointers(&before), fieldPointers(&after)
	var out []string
	for _, name := range config.RuleFieldNames {
		x, y := a[name], b[name]
		same := reflect.DeepEqual(x.Interface(), y.Interface()) || (x.Kind() == reflect.Slice && x.Len() == 0 && y.Len() == 0)
		if name == "use" {
			same = orNormal(before.Use) == orNormal(after.Use)
		}
		if !same || slices.Contains(already, name) {
			out = append(out, name)
		}
	}
	return out
}

func orNormal(use string) string {
	if use == "" {
		return config.RuleUseNormal
	}
	return use
}

func KeepEdited(compiled, current config.ExecutorRuleFields, edited []string) config.ExecutorRuleFields {
	out, from := fieldPointers(&compiled), fieldPointers(&current)
	for _, name := range edited {
		if dst, ok := out[name]; ok {
			dst.Set(from[name])
		}
	}
	return compiled
}
