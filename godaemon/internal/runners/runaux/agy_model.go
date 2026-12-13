package runaux

import (
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const agyFooterLines = 3

func AgyModelWithEffort(model, effort string) string {
	hasEffort := func(s string) bool {
		return s == "low" || s == "medium" || s == "high" || s == "xhigh"
	}
	last := model[strings.LastIndex(model, "-")+1:]
	if !strings.HasPrefix(model, "claude-") || hasEffort(last) {
		return model
	}
	if e := asciiLower(strings.TrimSpace(effort)); hasEffort(e) {
		return model + "-" + e
	}
	return model
}

func isAgyRule(line string) bool {
	t := strings.TrimSpace(line)
	if utf8.RuneCountInString(t) < 10 {
		return false
	}
	if composer.IsAgyUsageRule(t) {
		return true
	}
	for _, r := range t {
		if r != '─' {
			return false
		}
	}
	return true
}

func agyFooterTail(lines []string) ([]string, bool) {
	end := -1
	for j := len(lines) - 1; j >= 0; j-- {
		if strings.TrimSpace(lines[j]) != "" {
			end = j + 1
			break
		}
	}
	if end < 0 {
		return nil, false
	}
	rule := -1
	for j := end - 1; j >= 0; j-- {
		if isAgyRule(lines[j]) {
			rule = j
			break
		}
	}
	if rule < 0 {
		return nil, false
	}
	tail := lines[rule+1 : end]
	if len(tail) == 0 || len(tail) > agyFooterLines {
		return nil, false
	}
	return tail, true
}

func AgyFooterIsOrchestrator(screen string) bool {
	tail, ok := agyFooterTail(rustLines(screen))
	if !ok {
		return false
	}
	for _, l := range tail {
		if strings.Contains(l, "Orchestrator") {
			return true
		}
	}
	return false
}

func AgyFooterModel(screen string) (string, bool) {
	tail, ok := agyFooterTail(rustLines(screen))
	if !ok {
		return "", false
	}
	for _, l := range tail {
		if strings.Contains(l, "Orchestrator") {
			return "", false
		}
	}
	for j := len(tail) - 1; j >= 0; j-- {
		line := tail[j]
		at := strings.LastIndex(line, "Gemini ")
		if at < 0 {
			continue
		}
		name, rest, ok := strings.Cut(strings.TrimSpace(line[at:]), " · ")
		if !ok {
			continue
		}
		effort, _, _ := strings.Cut(rest, " · ")
		effort = strings.TrimSpace(effort)
		if effort == "" || !allASCIIAlnum(effort) {
			continue
		}
		slug := asciiLower(strings.Join(strings.Fields(name), "-") + "-" + effort)
		if AgyModelAllowed(slug) {
			return slug, true
		}
	}
	return "", false
}

func AgyDisplayNameToSlug(display string) (string, bool) {
	trimmed := strings.TrimSpace(display)
	withoutClose, ok := strings.CutSuffix(trimmed, ")")
	if !ok {
		return "", false
	}
	at := strings.LastIndex(withoutClose, "(")
	if at < 0 {
		return "", false
	}
	head := strings.TrimSpace(withoutClose[:at])
	paren := asciiLower(strings.TrimSpace(withoutClose[at+1:]))
	if asciiLower(head) == "orchestrator" {
		family := paren
		if paren == "argon" {
			family = "g1-pro"
		}
		slug := "gemini-pro-orchestrator-" + family
		if !AgyIsOrchestrator(slug) {
			return "", false
		}
		return slug, true
	}
	if paren == "" || !allASCIIAlnum(paren) {
		return "", false
	}
	lowerHead := asciiLower(head)
	var slug string
	switch {
	case strings.HasPrefix(lowerHead, "claude "):
		slug = asciiLower(strings.ReplaceAll(strings.Join(strings.Fields(head), "-"), ".", "-") + "-" + paren)
	case strings.HasPrefix(lowerHead, "gemini "):
		slug = asciiLower(strings.Join(strings.Fields(head), "-") + "-" + paren)
	default:
		return "", false
	}
	if !AgyModelAllowed(slug) {
		return "", false
	}
	return slug, true
}

func AgyModelFallback(models []Model, model string) (string, bool) {
	if len(models) == 0 {
		return "", false
	}
	for _, m := range models {
		if m["id"] == model {
			return "", false
		}
	}
	pick := models[0]
	for _, m := range models {
		if d, ok := m["is_default"].(bool); ok && d {
			pick = m
			break
		}
	}
	id, ok := pick["id"].(string)
	return id, ok
}

func allASCIIAlnum(s string) bool {
	for _, r := range s {
		if !isASCIIAlnum(r) {
			return false
		}
	}
	return true
}
