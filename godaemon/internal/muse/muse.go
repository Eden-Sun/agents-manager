package muse

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const (
	Kind              = "muse"
	ConfigHomeVar     = "XDG_CONFIG_HOME"
	DefaultEffort     = "high"
	ContributorSuffix = "-contributor"

	quotaSource = "muse-usage"
	provider    = "meta"
)

var (
	EffortOrder     = [...]string{"minimal", "low", "medium", "high", "xhigh", "max"}
	FallbackEfforts = [...]string{"minimal", "low", "medium", "high", "xhigh"}
)

type Model = map[string]any

func CatalogScript() string {
	return "for f in \"${XDG_DATA_HOME:-$HOME/.local/share}\"/muse/model-catalog/*.json; do [ -f \"$f\" ] && head -c 1048576 \"$f\" && echo; done 2>/dev/null || true\n"
}

func SettingsScript(configHome *string) string {
	path := `"$HOME/.config/muse/settings.json"`
	if configHome != nil {
		path = hosts.SHQuote(*configHome) + "/muse/settings.json"
	}
	return "[ -f " + path + " ] && head -c 1048576 " + path + " 2>/dev/null || true\n"
}

func CLIScript(exe string, configHome *string, args string) string {
	env := ""
	if configHome != nil {
		env = ConfigHomeVar + "=" + hosts.SHQuote(*configHome) + "; export " + ConfigHomeVar + "; "
	}
	return "cd \"$HOME\" && { " + env + "MUSE_NO_AUTO_UPDATE=1 " + hosts.SHQuote(exe) + " " + args + " </dev/null 2>&1 || true; }\n"
}

func NotLoggedIn(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if IsAuthFailureLine(line) {
			return true
		}
	}
	t := asciiLower(text)
	if strings.Contains(t, "keychain is locked") || strings.Contains(t, "unlock-keychain") {
		return false
	}
	return strings.Contains(t, "not logged in") || strings.Contains(t, "missing meta credentials")
}

func isModelID(line string) bool {
	if line == "" || line[0] < 'a' || line[0] > 'z' || !strings.Contains(line, "-") {
		return false
	}
	return allBytes(line, func(c byte) bool {
		return c >= 'a' && c <= 'z' || isDigit(c) || c == '.' || c == '-'
	})
}

func IDsFromText(text string) []string {
	ids := []string{}
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if isModelID(line) && !seen[line] {
			seen[line] = true
			ids = append(ids, line)
		}
	}
	return ids
}

func catalogRows(catalog string) []any {
	var rows []any
	for _, doc := range decodeJSONStream(catalog) {
		if p, ok := strAt(doc, "provider_id"); ok && p != provider {
			continue
		}
		list, _ := listAt(doc, "rows")
		rows = append(rows, list...)
	}
	return rows
}

func effortsOf(row any) []any {
	tiers := map[string]bool{}
	variants, _ := listAt(row, "reasoning_effort_variants")
	for _, v := range variants {
		if t, ok := strAt(v, "tier"); ok {
			tiers[t] = true
		}
	}
	efforts := []any{}
	for _, e := range EffortOrder {
		if tiers[e] {
			efforts = append(efforts, e)
		}
	}
	if len(efforts) == 0 {
		for _, e := range FallbackEfforts {
			efforts = append(efforts, e)
		}
	}
	return efforts
}

func rememberedEffort(settings any, id string) (string, bool) {
	perModel, _ := lookup(settings, "model_reasoning_efforts")
	if v, ok := lookup(perModel, id); ok {
		s, ok := v.(string)
		return s, ok
	}
	return strAt(settings, "reasoning_effort")
}

func modelRow(id string, row, settings any) Model {
	name, ok := strAt(row, "display_label")
	if !ok {
		name = id
	}
	isDefault, _ := boolAt(row, "is_default")
	m := Model{
		"id":             id,
		"display_name":   name,
		"description":    "",
		"is_default":     isDefault,
		"default_effort": DefaultEffort,
		"efforts":        effortsOf(row),
		"service_tiers":  []any{},
	}
	if n, ok := u64At(row, "context_limit"); ok {
		m["context_window"] = n
	}
	if e, ok := rememberedEffort(settings, id); ok {
		m["account_default_effort"] = e
	}
	return m
}

func Models(listText, catalog, settings string) []Model {
	rows := map[string]any{}
	for _, r := range catalogRows(catalog) {
		if id, ok := strAt(r, "model_id"); ok {
			if _, dup := rows[id]; !dup {
				rows[id] = r
			}
		}
	}
	remembered, _ := decodeJSON(settings)
	ids := IDsFromText(listText)
	listed := make(map[string]bool, len(ids))
	for _, id := range ids {
		listed[id] = true
	}
	out := []Model{}
	for _, id := range ids {
		out = append(out, modelRow(id, rows[id], remembered))
		variant := id + ContributorSuffix
		if listed[variant] {
			continue
		}
		if r, ok := rows[variant]; ok {
			out = append(out, modelRow(variant, r, remembered))
		}
	}
	return out
}

func usageWindow(allowance any, name string) *quota.Window {
	w, _ := lookup(allowance, name)
	used, ok := f64At(w, "usedPercent")
	if !ok {
		return nil
	}
	if used < 0 {
		used = 0
	}
	if used > 100 {
		used = 100
	}
	return &quota.Window{UsedPct: used, ResetsAt: timeAt(w, "resetsAtMs")}
}

func timeAt(v any, key string) *string {
	x, _ := lookup(v, key)
	if s, ok := quota.UnixToRFC3339(x); ok {
		return &s
	}
	return nil
}

func QuotaFromUsage(text string) *quota.Quota {
	var doc any
	found := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		if doc, found = decodeJSON(line); found {
			break
		}
	}
	allowance, _ := lookup(doc, "allowance")
	five, seven := usageWindow(allowance, "window"), usageWindow(allowance, "weekly")
	if five == nil && seven == nil {
		return nil
	}
	q := &quota.Quota{FiveHour: five, SevenDay: seven, Source: quotaSource, Host: quota.LocalHost}
	if tier, ok := strAt(allowance, "tier"); ok {
		q.Plan = &tier
	}
	if at := timeAt(allowance, "asOfMs"); at != nil {
		q.UpdatedAt = *at
	} else {
		q.UpdatedAt = quota.NowString()
	}
	if q.Plan != nil {
		stamp := q.UpdatedAt
		q.PlanObservedAt = &stamp
	}
	return q
}
