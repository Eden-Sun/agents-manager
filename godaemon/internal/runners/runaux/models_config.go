package runaux

import (
	"strings"

	"github.com/BurntSushi/toml"
)

var grokEffortOrder = []string{"low", "medium", "high", "xhigh"}

func sortGrokEfforts(ids []string) []string {
	known := []string{}
	for _, k := range grokEffortOrder {
		for _, id := range ids {
			if id == k {
				known = append(known, k)
				break
			}
		}
	}
	for _, id := range ids {
		if !containsString(known, id) {
			known = append(known, id)
		}
	}
	return known
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func jsonPointerLookup(v any, pointer string) (any, bool) {
	if pointer == "" {
		return v, true
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, false
	}
	cur := v
	for _, tok := range strings.Split(pointer[1:], "/") {
		tok = strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")
		next, ok := lookup(cur, tok)
		if !ok {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func grokEffortsFromCache(cache any, modelID string) ([]string, *string, bool) {
	raw, ok := jsonPointerLookup(cache, "/models/"+modelID+"/info/reasoning_efforts")
	if !ok {
		return nil, nil, false
	}
	efforts, ok := asList(raw)
	if !ok || len(efforts) == 0 {
		return nil, nil, false
	}
	var ids []string
	var def *string
	for _, e := range efforts {
		var id string
		if val, ok := lookup(e, "value"); ok {
			s, _ := val.(string)
			id = s
		} else if val, ok := lookup(e, "id"); ok {
			s, _ := val.(string)
			id = s
		}
		if id == "" {
			continue
		}
		if d, ok := boolAt(e, "default"); ok && d {
			x := id
			def = &x
		}
		if !containsString(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil, false
	}
	return sortGrokEfforts(ids), def, true
}

func EnrichGrokModels(models []Model, cacheText, cfgText string) []Model {
	cache, ok := decodeJSON(cacheText)
	if !ok {
		cache = nil
	}
	cfgDefault := GrokDefaultEffortFromConfig(cfgText)
	for _, m := range models {
		id, _ := m["id"].(string)
		if efforts, def, ok := grokEffortsFromCache(cache, id); ok {
			m["efforts"] = stringsToAny(efforts)
			if def != nil {
				m["default_effort"] = *def
			} else if cfgDefault != nil {
				m["default_effort"] = *cfgDefault
			} else {
				m["default_effort"] = nil
			}
		} else if cfgDefault != nil {
			m["default_effort"] = *cfgDefault
		}
	}
	return models
}

func stringsToAny(list []string) []any {
	out := make([]any, 0, len(list))
	for _, s := range list {
		out = append(out, s)
	}
	return out
}

func GrokDefaultEffortFromConfig(text string) *string {
	var doc map[string]any
	if _, err := toml.Decode(text, &doc); err != nil {
		return nil
	}
	pick := func(t map[string]any) *string {
		s, ok := t["default_reasoning_effort"].(string)
		if !ok {
			return nil
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return nil
		}
		return &s
	}
	if v := pick(doc); v != nil {
		return v
	}
	if models, ok := doc["models"].(map[string]any); ok {
		return pick(models)
	}
	return nil
}

func CodexApplyIdentityConfig(models []Model, cfgText string) []Model {
	var doc map[string]any
	if _, err := toml.Decode(cfgText, &doc); err != nil {
		return models
	}
	top := func(key string) (string, bool) {
		s, ok := doc[key].(string)
		s = strings.TrimSpace(s)
		return s, ok && s != ""
	}
	if model, ok := top("model"); ok {
		target := CanonicalModel("codex", model)
		for _, m := range models {
			m["is_default"] = m["id"] == target
		}
	}
	if effort, ok := top("model_reasoning_effort"); ok {
		for _, m := range models {
			if m["is_default"] == true {
				m["default_effort"] = effort
			}
		}
	}
	return models
}
