package relaytitle

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const titleMax = 80

var doneWords = [4]string{"已合入", "已合併", "已上線", "已關閉"}

func Title(prompt string) string {
	raw := ""
	found := false
	for _, part := range splitSentences(prompt) {
		s := strings.TrimSpace(part)
		if s != "" && !strings.HasPrefix(s, "你是") && !containsDone(s) {
			raw, found = s, true
			break
		}
	}
	if !found {
		for _, l := range strings.Split(prompt, "\n") {
			if t := strings.TrimSpace(l); t != "" {
				raw = t
				break
			}
		}
	}
	return clamp(leadWithIssue(shortenPaths(raw)))
}

func splitSentences(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == '。' || r == '\n' })
}

func containsDone(s string) bool {
	for _, w := range doneWords {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

func isPathLead(c rune) bool {
	return unicode.IsSpace(c) || strings.ContainsRune("（(「\"'`：，,", c)
}

func isPathEnd(c rune) bool {
	return unicode.IsSpace(c) || strings.ContainsRune("，。、）)」\"'`,;；（(", c)
}

func shortenPaths(s string) string {
	chars := []rune(s)
	var out strings.Builder
	for i := 0; i < len(chars); {
		if chars[i] == '/' && (i == 0 || isPathLead(chars[i-1])) {
			end := len(chars)
			for j := i; j < len(chars); j++ {
				if isPathEnd(chars[j]) {
					end = j
					break
				}
			}
			seg := string(chars[i:end])
			out.WriteString(lastNonEmpty(seg))
			i = end
			continue
		}
		out.WriteRune(chars[i])
		i++
	}
	return out.String()
}

func lastNonEmpty(seg string) string {
	parts := strings.Split(seg, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] != "" {
			return parts[i]
		}
	}
	return seg
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func leadWithIssue(s string) string {
	at := -1
	for p := 0; p < len(s); p++ {
		if s[p] == '#' && p+1 < len(s) && isDigit(s[p+1]) {
			at = p
			break
		}
	}
	if at < 0 {
		return strings.Join(strings.Fields(s), " ")
	}
	end := at + 1
	for end < len(s) && isDigit(s[end]) {
		end++
	}
	rest := strings.Join(strings.Fields(s[:at]+s[end:]), " ")
	return s[at:end] + " " + rest
}

func clamp(s string) string {
	if utf8.RuneCountInString(s) <= titleMax {
		return s
	}
	return string([]rune(s)[:titleMax-1]) + "…"
}
