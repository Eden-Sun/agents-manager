package runaux

import (
	"sort"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

var claudeEfforts = config.EffortsForKind("claude")

const claudeBuiltinDefaultEffort = "medium"

var claudeCurrentModelIDs = [][2]string{
	{"opus", "claude-opus-5-5"},
	{"sonnet", "claude-sonnet-5-5"},
	{"haiku", "claude-haiku-5-5"},
	{"fable", "claude-fable-5-1"},
}

var claudeFamilies = []string{"opus", "sonnet", "haiku", "fable"}

func ParseClaudeEffortSettings(text string) (*string, map[string]string) {
	perModel := map[string]string{}
	v, ok := decodeJSON(text)
	if !ok {
		return nil, perModel
	}
	var global *string
	if s, ok := strAt(v, "effortLevel"); ok {
		global = &s
	}
	if obj, ok := lookup(v, "modelSettings"); ok {
		if m, ok := asMap(obj); ok {
			for id, settings := range m {
				if e, ok := strAt(settings, "effortLevel"); ok {
					perModel[id] = e
				}
			}
		}
	}
	return global, perModel
}

func ParseClaudeDefaultModel(text string) *string {
	v, ok := decodeJSON(text)
	if !ok {
		return nil
	}
	s, ok := strAt(v, "model")
	s = strings.TrimSpace(s)
	if !ok || s == "" {
		return nil
	}
	return &s
}

func ClaudeBuiltinDefaultEffort(_ string) string {
	return claudeBuiltinDefaultEffort
}

func ClaudeGlobalEffortApplies(model string) bool {
	m := asciiLower(strings.TrimSpace(model))
	if cur, ok := ClaudeCurrentModelID(m); ok {
		m = cur
	}
	return !strings.HasPrefix(m, "claude-opus-5-5")
}

func ClaudeCurrentModelID(alias string) (string, bool) {
	a := asciiLower(strings.TrimSpace(alias))
	for _, pair := range claudeCurrentModelIDs {
		if pair[0] == a {
			return pair[1], true
		}
	}
	return "", false
}

func ClaudeEffortOverride(perModel map[string]string, model string) (string, bool) {
	m := asciiLower(strings.TrimSpace(model))
	key := m
	if cur, ok := ClaudeCurrentModelID(m); ok {
		key = cur
	}
	keys := make([]string, 0, len(perModel))
	for k := range perModel {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if asciiLower(k) == key {
			return perModel[k], true
		}
	}
	return "", false
}

func ClaudeAccountEffort(global *string, perModel map[string]string, model string) (string, bool) {
	if e, ok := ClaudeEffortOverride(perModel, model); ok {
		return e, true
	}
	if global != nil && ClaudeGlobalEffortApplies(model) {
		return *global, true
	}
	return "", false
}

func ClaudeAliasOf(model string) (string, bool) {
	base := asciiLower(strings.TrimSpace(strings.SplitN(model, "[", 2)[0]))
	for _, a := range claudeFamilies {
		if base == a || base == "claude-"+a || strings.HasPrefix(base, "claude-"+a+"-") {
			return a, true
		}
	}
	return "", false
}

func ClaudeMetaAPIModels() []Model {
	return []Model{
		{
			"id": muse.APIModelID, "display_name": muse.APIDisplayName, "description": "",
			"is_default": false, "default_effort": claudeBuiltinDefaultEffort,
			"account_default_effort": nil, "efforts": stringsToAny(claudeEfforts), "service_tiers": []any{},
		},
		{
			"id": muse.APIModelWonderID, "display_name": muse.APIWonderDisplay, "description": "",
			"is_default": false, "default_effort": claudeBuiltinDefaultEffort,
			"account_default_effort": nil, "efforts": stringsToAny(claudeEfforts), "service_tiers": []any{},
		},
	}
}

func ClaudeStaticModels(global *string, perModel map[string]string, defaultModel *string) []Model {
	defaultAlias, hasDefault := "", false
	if defaultModel != nil {
		defaultAlias, hasDefault = ClaudeAliasOf(*defaultModel)
	}
	out := make([]Model, 0, len(claudeFamilies))
	for _, id := range claudeFamilies {
		builtin := ClaudeBuiltinDefaultEffort(id)
		var account any
		if e, ok := ClaudeAccountEffort(global, perModel, id); ok && e != builtin {
			account = e
		}
		out = append(out, Model{
			"id": id, "display_name": id, "description": "",
			"is_default":             hasDefault && defaultAlias == id,
			"default_effort":         builtin,
			"account_default_effort": account,
			"efforts":                stringsToAny(claudeEfforts),
			"service_tiers":          []any{},
		})
	}
	return out
}
