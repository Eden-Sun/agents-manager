package runaux

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const (
	AgyDefaultModel = "gemini-3.8-flash-medium"
	clientInfo      = `{"name":"agents-manager","title":"agents-manager","version":"0.1"}`
)

func RPCLines(id uint64, method string, params any) ([]string, error) {
	req, err := encodeJSON(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	return []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":` + clientInfo + `}}`,
		`{"jsonrpc":"2.0","method":"initialized"}`,
		req,
	}, nil
}

func FindResponse(text string, id uint64) (any, bool, error) {
	for _, line := range strings.Split(text, "\n") {
		v, ok := decodeJSON(strings.TrimSpace(line))
		if !ok {
			continue
		}
		got, ok := lookup(v, "id")
		if !ok {
			continue
		}
		if u, ok := u64Of(got); !ok || u != id {
			continue
		}
		if errV, ok := lookup(v, "error"); ok {
			s, err := encodeJSON(errV)
			if err != nil {
				return nil, true, err
			}
			return nil, true, fmt.Errorf("codex app-server error: %s", s)
		}
		result, _ := lookup(v, "result")
		return result, true, nil
	}
	return nil, false, nil
}

func CodexModelsFromRPC(result any) []Model {
	arr, ok := listAt(result, "data")
	out := []Model{}
	if !ok {
		return out
	}
	remappedDefault, hasRemapped := "", false
	for _, m := range arr {
		if d, _ := boolAt(m, "isDefault"); d {
			if id, ok := strAt(m, "id"); ok {
				remappedDefault, hasRemapped = RemapDeprecatedModel("codex", id)
			}
			break
		}
	}
	for _, m := range arr {
		id, ok := strAt(m, "id")
		if !ok {
			continue
		}
		if _, retired := RemapDeprecatedModel("codex", id); retired {
			continue
		}
		efforts := []any{}
		if list, ok := listAt(m, "supportedReasoningEfforts"); ok {
			for _, e := range list {
				if s, ok := strAt(e, "reasoningEffort"); ok {
					efforts = append(efforts, s)
				}
			}
		}
		tiers := []any{}
		if list, ok := listAt(m, "serviceTiers"); ok {
			for _, t := range list {
				tiers = append(tiers, map[string]any{
					"id":          strOrEmpty(t, "id"),
					"name":        strOrEmpty(t, "name"),
					"description": strOrEmpty(t, "description"),
				})
			}
		}
		isDefault := false
		if hasRemapped {
			isDefault = remappedDefault == id
		} else {
			isDefault, _ = boolAt(m, "isDefault")
		}
		defEffort, defOK := strAt(m, "defaultReasoningEffort")
		out = append(out, map[string]any{
			"id":             id,
			"display_name":   strOrEmpty(m, "displayName"),
			"description":    strOrEmpty(m, "description"),
			"is_default":     isDefault,
			"default_effort": strOrNil(defEffort, defOK),
			"efforts":        efforts,
			"service_tiers":  tiers,
		})
	}
	return out
}

func AgyModelAllowed(slug string) bool {
	if AgyIsOrchestrator(slug) {
		return true
	}
	if strings.HasPrefix(slug, "claude-") {
		return agyClaudeSlugOK(slug)
	}
	rest, ok := strings.CutPrefix(slug, "gemini-")
	if !ok {
		return false
	}
	if agyFamilySlugOK(rest) {
		return true
	}
	ver, _, _ := strings.Cut(rest, "-")
	parts := strings.Split(ver, ".")
	major, err := strconv.ParseUint(parts[0], 10, 32)
	if err != nil {
		return false
	}
	minor := uint64(0)
	if len(parts) >= 2 {
		minor, err = strconv.ParseUint(parts[1], 10, 32)
		if err != nil {
			return false
		}
	}
	if len(parts) > 2 {
		return false
	}
	return major > 3 || (major == 3 && minor >= 8)
}

func agyFamilySlugOK(rest string) bool {
	family, effort, ok := strings.Cut(rest, "-")
	if !ok || family == "" || family == "pro" {
		return false
	}
	for _, r := range family {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	switch effort {
	case "low", "medium", "high", "xhigh":
		return true
	}
	return false
}

func agyClaudeSlugOK(slug string) bool {
	rest, ok := strings.CutPrefix(slug, "claude-")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "-")
	switch parts[len(parts)-1] {
	case "low", "medium", "high", "xhigh":
		parts = parts[:len(parts)-1]
	}
	if len(parts) == 0 {
		return false
	}
	family, versions := parts[0], parts[1:]
	if family == "" || !allLowerASCII(family) || len(versions) == 0 {
		return false
	}
	for _, v := range versions {
		if v == "" || !allDigits(v) {
			return false
		}
	}
	return true
}

func allLowerASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func AgyIsOrchestrator(slug string) bool {
	if slug == "gemini-pro-orchestrator" {
		return true
	}
	fam, ok := strings.CutPrefix(slug, "gemini-pro-orchestrator-")
	if !ok || fam == "" {
		return false
	}
	for i := 0; i < len(fam); i++ {
		c := fam[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func AgyModelsFromText(text string) []Model {
	models := []Model{}
	for _, line := range rustLines(text) {
		cols := strings.Split(line, "\t")
		id := strings.TrimSpace(cols[0])
		if !AgyModelAllowed(id) {
			continue
		}
		name := id
		if len(cols) > 1 {
			if n := strings.TrimSpace(cols[1]); n != "" {
				name = n
			}
		}
		models = append(models, Model{
			"id": id, "display_name": name, "description": "", "is_default": false,
			"default_effort": nil, "efforts": []any{}, "service_tiers": []any{},
		})
	}
	sort.SliceStable(models, func(i, j int) bool {
		return (models[i]["id"] == AgyDefaultModel) && models[j]["id"] != AgyDefaultModel
	})
	if len(models) > 0 {
		models[0]["is_default"] = true
	}
	return models
}

func AgyModelsFromScreen(screen string) []Model {
	var tabbed strings.Builder
	for _, line := range rustLines(screen) {
		line = strings.TrimSpace(line)
		if i := strings.IndexFunc(line, unicode.IsSpace); i >= 0 {
			tabbed.WriteString(line[:i] + "\t" + strings.TrimSpace(line[i:]) + "\n")
		} else {
			tabbed.WriteString(line + "\n")
		}
	}
	return AgyModelsFromText(tabbed.String())
}

func AgyModelsScript(exe string, home *string) string {
	env := ""
	if home != nil {
		env = HomeEnvPrefix("HOME", *home)
	}
	return env + `d=$(mktemp -d 2>/dev/null) || exit 1; cd "$d" || exit 1; ` +
		"AGY_CLI_DISABLE_AUTO_UPDATE=true " + hosts.SHQuote(exe) + ` models </dev/null; rc=$?; cd / ; rm -rf "$d"; exit $rc`
}

func AgyStaticModels() []Model {
	entries := [][2]string{
		{"gemini-3.8-flash-medium", "Gemini 3.8 Flash (Medium)"},
		{"gemini-3.8-flash-low", "Gemini 3.8 Flash (Low)"},
		{"gemini-3.8-flash-high", "Gemini 3.8 Flash (High)"},
		{"gemini-4-hydrogen-low", "Gemini 4 Hydrogen (Low)"},
		{"gemini-4-hydrogen-medium", "Gemini 4 Hydrogen (Medium)"},
		{"gemini-4-hydrogen-high", "Gemini 4 Hydrogen (High)"},
		{"gemini-4-hydrogen-xhigh", "Gemini 4 Hydrogen (XHigh)"},
		{"gemini-4-argon-low", "Gemini 4 Argon (Low)"},
		{"gemini-4-argon-medium", "Gemini 4 Argon (Medium)"},
		{"gemini-4-argon-high", "Gemini 4 Argon (High)"},
		{"gemini-4-neon-low", "Gemini 4 Neon (Low)"},
		{"gemini-4-neon-medium", "Gemini 4 Neon (Medium)"},
		{"gemini-4-neon-high", "Gemini 4 Neon (High)"},
		{"gemini-4-neon-xhigh", "Gemini 4 Neon (XHigh)"},
	}
	out := make([]Model, 0, len(entries))
	for i, e := range entries {
		out = append(out, Model{
			"id": e[0], "display_name": e[1], "description": "", "is_default": i == 0,
			"default_effort": nil, "efforts": []any{}, "service_tiers": []any{},
		})
	}
	return out
}

func RemapDeprecatedModel(kind, model string) (string, bool) {
	if kind == "agy" && !AgyModelAllowed(model) {
		return AgyDefaultModel, true
	}
	switch {
	case kind == "codex" && (model == "gpt-5.6-sol" || model == "gpt-5.6-terra" || model == "gpt-6-sol"):
		return "gpt-6.1-sol", true
	case kind == "codex" && model == "gpt-5.6-luna":
		return "gpt-6-luna", true
	case kind == "claude" && model == "opus":
		return "claude-opus-5-5", true
	}
	return "", false
}

func CanonicalModel(kind, model string) string {
	if r, ok := RemapDeprecatedModel(kind, model); ok {
		return r
	}
	return model
}

type seenID struct {
	name string
	mark bool
}

func GrokModelsFromText(text string) []Model {
	defaultModel, hasDefault := "", false
	var ids []seenID
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if d, ok := strings.CutPrefix(line, "Default model:"); ok {
			defaultModel, hasDefault = strings.TrimSpace(d), true
			continue
		}
		rest, ok := strings.CutPrefix(line, "- ")
		if !ok {
			rest, ok = strings.CutPrefix(line, "* ")
			if !ok {
				continue
			}
		}
		mark := strings.HasPrefix(line, "*") || strings.Contains(rest, "(default)")
		id := ""
		if fields := strings.Fields(rest); len(fields) > 0 {
			id = fields[0]
		}
		if id == "" || seenIDIn(ids, id) {
			continue
		}
		ids = append(ids, seenID{id, mark})
	}
	out := make([]Model, 0, len(ids))
	for _, s := range ids {
		isDefault := s.mark || (hasDefault && defaultModel == s.name)
		out = append(out, Model{
			"id": s.name, "display_name": s.name, "description": "", "is_default": isDefault,
			"default_effort": nil, "efforts": []any{"low", "medium", "high"}, "service_tiers": []any{},
		})
	}
	return out
}

func seenIDIn(list []seenID, id string) bool {
	for _, x := range list {
		if x.name == id {
			return true
		}
	}
	return false
}
