package screen

import (
	"slices"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const menuBlockLines = 16

func isGrokNoise(s string) bool {
	if branchCwdRow(s) || s == "Coming from Claude Code? Resume your session from moments ago using ctrl+u" {
		return true
	}
	if strings.HasPrefix(s, "◆") || isGrokWorkedFooter(s) || strings.Contains(s, "[hooks:") || isGrokHooksLoadError(s) {
		return true
	}
	if strings.HasPrefix(s, "Help improve Grok") ||
		strings.HasPrefix(s, "Off by default.") ||
		s == "settings." ||
		strings.HasPrefix(s, "Read Terms and Privacy") ||
		s == "[stable]" ||
		isGrokBanner(s) {
		return true
	}
	if strings.Contains(s, "Ctrl+.:shortcuts") || strings.Contains(s, "Shift+Tab:mode") || strings.Contains(s, "Esc:cancel") || strings.HasSuffix(strings.TrimSpace(s), "Shortcuts Ctrl+.") {
		return true
	}
	if i := strings.LastIndex(s, "  "); i >= 0 {
		t := strings.TrimSpace(s[i+2:])
		if strings.HasSuffix(t, "K") && strings.Contains(t, " / ") && isGrokUsageChars(t) {
			return true
		}
	}
	return false
}

func isGrokHooksLoadError(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "Hooks loaded with ") && strings.Contains(s, " error") && strings.HasSuffix(s, "See /hooks or grok inspect.")
}

func branchCwdRow(s string) bool {
	rest, ok := strings.CutPrefix(s, "")
	if !ok {
		return false
	}
	branch, cwd, found := cutFirstSpace(strings.TrimLeftFunc(rest, unicode.IsSpace))
	if !found {
		return false
	}
	cwd = strings.TrimLeftFunc(cwd, unicode.IsSpace)
	return branch != "" && (strings.HasPrefix(cwd, "~/") || strings.HasPrefix(cwd, "/"))
}

func cutFirstSpace(s string) (string, string, bool) {
	for i, r := range s {
		if unicode.IsSpace(r) {
			return s[:i], s[i+len(string(r)):], true
		}
	}
	return "", "", false
}

func isGrokUsageChars(t string) bool {
	for _, r := range t {
		if !(('0' <= r && r <= '9') || r == 'K' || r == ' ' || r == '/' || r == '.') {
			return false
		}
	}
	return true
}

func isGrokWorkedFooter(s string) bool {
	rest, ok := strings.CutPrefix(s, "Worked for ")
	if !ok {
		return false
	}
	tok := ""
	if f := strings.Fields(rest); len(f) > 0 {
		tok = f[0]
	}
	if tok == "" || tok[0] < '0' || tok[0] > '9' {
		return false
	}
	last := tok[len(tok)-1]
	return last == 's' || last == 'm' || last == 'h'
}

func isGrokBanner(s string) bool {
	rest, ok := strings.CutPrefix(s, "Grok Build ")
	if !ok {
		return false
	}
	t := strings.TrimLeft(strings.TrimLeftFunc(rest, unicode.IsSpace), "v")
	return t != "" && '0' <= t[0] && t[0] <= '9'
}

func GrokLimitWindow(line string) (window string, hours int64) {
	low := asciiLower(line)
	switch {
	case strings.Contains(low, "weekly"):
		return "seven_day", 24 * 7
	case strings.Contains(low, "session") || strings.Contains(low, "5-hour"):
		return "five_hour", 5
	case strings.Contains(low, "daily"):
		return "", 24
	default:
		return "", 5
	}
}

func GrokLimitNoticeLines(text string) []string {
	lines := composer.Lines(text)
	titleAt, ok := bottomMenuTitle(lines)
	if !ok {
		return nil
	}
	var out []string
	for _, line := range lines[max(0, titleAt-menuBlockLines) : titleAt+1] {
		if n, hit := GrokLimitHitLine(line); hit && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	slices.SortStableFunc(out, func(a, b string) int {
		aw, _ := GrokLimitWindow(a)
		bw, _ := GrokLimitWindow(b)
		return boolRank(aw == "") - boolRank(bw == "")
	})
	return out
}

func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}

func bottomMenuTitle(lines []string) (int, bool) {
	titleAt := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if isGrokLimitTitle(asciiLower(grokUnframed(lines[i]))) {
			titleAt = i
			break
		}
	}
	if titleAt < 0 {
		return 0, false
	}
	options := 0
	for _, line := range lines[titleAt+1:] {
		s := grokUnframed(line)
		if s == "" {
			continue
		}
		if isMenuOptionRow(s) {
			options++
		} else if !isMenuChrome(s) {
			return 0, false
		}
	}
	return titleAt, options >= 2
}

func grokUnframed(line string) string {
	return strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "┃│▌|"))
}

func isMenuOptionRow(s string) bool {
	rest := strings.TrimLeftFunc(s, func(r rune) bool { return '0' <= r && r <= '9' })
	return len(rest) < len(s) && strings.HasPrefix(strings.TrimLeftFunc(rest, unicode.IsSpace), "(") && strings.Contains(rest, ")")
}

func isMenuChrome(s string) bool {
	low := asciiLower(s)
	for _, k := range []string{"navigate", "enter:submit", "tab:next answer", "esc:scrollback", "shift+x:dismiss"} {
		if strings.Contains(low, k) {
			return true
		}
	}
	return strings.Contains(low, " | ") && strings.Contains(low, "%")
}
