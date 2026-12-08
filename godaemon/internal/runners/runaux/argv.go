package runaux

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func argvFlag(arg string) (flag, inline string, hasInline bool) {
	if f, v, ok := strings.Cut(arg, "="); ok && strings.HasPrefix(f, "-") {
		return f, v, true
	}
	return arg, "", false
}

func argvAssignment(s, key string) (string, bool) {
	k, v, ok := strings.Cut(s, "=")
	if !ok || strings.TrimSpace(k) != key {
		return "", false
	}
	return trimQuotes(strings.TrimSpace(v)), true
}

func trimQuotes(v string) string {
	return strings.Trim(strings.Trim(v, `"`), "'")
}

func ModelEffortFromArgv(kind string, argv []string) (string, string) {
	var model, effort string
	var hasModel bool
	i := 0
	for i < len(argv) {
		arg := argv[i]
		if arg == "--" {
			break
		}
		flag, inline, hasInline := argvFlag(arg)
		next := func() (string, bool) {
			if hasInline {
				return inline, true
			}
			if i+1 >= len(argv) || strings.HasPrefix(argv[i+1], "-") {
				return "", false
			}
			i++
			return argv[i], true
		}
		switch flag {
		case "--model", "-m":
			if v, ok := next(); ok {
				model, hasModel = v, true
			}
		case "--effort", "--reasoning-effort":
			if v, ok := next(); ok {
				effort = v
			}
		case "-c", "--config":
			if v, ok := next(); ok {
				if e, ok := argvAssignment(v, "model_reasoning_effort"); ok {
					effort = e
				}
				if m, ok := argvAssignment(v, "model"); ok {
					model, hasModel = m, true
				}
			}
		}
		i++
	}
	if hasModel {
		model = CanonicalModel(kind, strings.TrimSpace(model))
	}
	normalized, err := config.NormalizeEffort(kind, effort)
	if err != nil {
		normalized = ""
	}
	return model, normalized
}

func FastFromArgv(kind string, argv []string) (fast bool, known bool) {
	if kind != "codex" {
		return false, false
	}
	var tier string
	hasTier := false
	i := 0
	for i < len(argv) {
		arg := argv[i]
		if arg == "--" {
			break
		}
		flag, inline, hasInline := argvFlag(arg)
		if flag == "-c" || flag == "--config" {
			value, ok := inline, hasInline
			if !hasInline && i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "-") {
				value, ok = argv[i+1], true
				i++
			}
			if ok {
				if v, ok := argvAssignment(value, "service_tier"); ok {
					tier = asciiLower(v)
					hasTier = true
				}
			}
		}
		i++
	}
	if !hasTier {
		return false, false
	}
	switch tier {
	case "priority", "fast":
		return true, true
	case "", "default", "standard":
		return false, true
	}
	return false, false
}

func GrokTitleModelEffort(title string) (string, string) {
	t := strings.TrimSpace(title)
	rest, ok := strings.CutPrefix(t, "Grok ")
	if !ok {
		rest, ok = strings.CutPrefix(t, "grok ")
	}
	if !ok {
		return "", ""
	}
	fields := strings.Fields(rest)
	var model, effort string
	if len(fields) > 0 {
		v := strings.TrimFunc(fields[0], func(r rune) bool { return !isASCIIAlnum(r) && r != '.' })
		if v != "" && allDigitsOrDot(v) {
			model = "grok-" + v
		}
	}
	if len(fields) > 1 {
		v := strings.TrimFunc(fields[1], func(r rune) bool { return !isASCIIAlnum(r) })
		effort, _ = config.NormalizeEffort("grok", v)
	}
	return model, effort
}

func GrokComposerFragment(screen string) (string, bool) {
	const tailLines = 8
	lines := rustLines(screen)
	tail := lines[max(0, len(lines)-tailLines):]
	rel := -1
	for j := len(tail) - 1; j >= 0; j-- {
		if strings.HasPrefix(strings.TrimSpace(tail[j]), "╰") {
			rel = j
			break
		}
	}
	if rel < 0 {
		return "", false
	}
	joined := strings.TrimSpace(tail[rel])
	if !strings.Contains(joined, "╯") {
		end := min(rel+3, len(tail))
		for _, extra := range tail[rel+1 : end] {
			joined += " " + strings.TrimSpace(extra)
			if strings.Contains(extra, "╯") {
				break
			}
		}
	}
	idx := strings.Index(joined, "Grok ")
	if idx < 0 {
		idx = strings.Index(joined, "grok ")
	}
	if idx < 0 {
		return "", false
	}
	return joined[idx:], true
}

func GrokEffortFromScreen(screen string) string {
	fragment, ok := GrokComposerFragment(screen)
	if !ok {
		return ""
	}
	_, effort := GrokTitleModelEffort(fragment)
	return effort
}

func isASCIIAlnum(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func allDigitsOrDot(s string) bool {
	for _, r := range s {
		if !(r >= '0' && r <= '9') && r != '.' {
			return false
		}
	}
	return true
}
