package codexstatus

import (
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const footerTailLines = 8

var warningSuffixes = []string{"warning · f2 to view", "warnings · f2 to view", "· f2", ""}

type Footer struct {
	Line           string
	ContextUsedPct *float64
}

func ParseFooter(screen string) (Footer, bool) {
	lines := composer.Lines(screen)
	tail := lines[max(len(lines)-footerTailLines, 0):]
	var out Footer
	found := false
	for _, raw := range tail {
		row := withoutWarning(strings.TrimSpace(raw))
		if isModelRow(row) {
			out = Footer{Line: row, ContextUsedPct: contextPct(row)}
			found = true
		}
	}
	return out, found
}

func withoutWarning(row string) string {
	if head, _, ok := splitWarning(row); ok && head != "" {
		return head
	}
	return row
}

func splitWarning(row string) (string, int, bool) {
	i := strings.LastIndex(row, "⚠")
	if i < 0 {
		return "", 0, false
	}
	head, tail := row[:i], row[i:]
	counted, ok := strings.CutPrefix(tail, "⚠ ")
	if !ok || (head != "" && !strings.HasSuffix(head, "  ")) {
		return "", 0, false
	}
	n, rest, _ := strings.Cut(counted, " ")
	if n == "" || !allASCIIDigits(n) || !slices.Contains(warningSuffixes, rest) {
		return "", 0, false
	}
	count, err := strconv.Atoi(n)
	if err != nil {
		return "", 0, false
	}
	return strings.TrimRightFunc(head, unicode.IsSpace), count, true
}

func WarningCount(screen string) (int, bool) {
	lines := composer.Lines(screen)
	at, ok := composer.CodexComposerRow(lines)
	if !ok {
		return 0, false
	}
	count, warned, normal := 0, false, false
	from := composer.CodexBoundary(lines, at)
	for i := at + 1; from >= len(lines) && i < len(lines); i++ {
		if strings.TrimSpace(composer.StripANSI(lines[i])) == "" {
			from = i
		}
	}
	last := ""
	for _, raw := range lines[min(from, len(lines)):] {
		row := strings.TrimSpace(composer.StripANSI(raw))
		if head, n, ok := splitWarning(row); ok {
			count, warned, row = n, true, head
		}
		if row == "" {
			continue
		}
		last = row
		normal = normal || strings.Contains(row, "for shortcuts") || strings.HasPrefix(row, "← for agents")
	}
	return count, warned || normal || isModelRow(last)
}

func allASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isModelRow(row string) bool {
	head, rest, ok := strings.Cut(row, "·")
	if !ok {
		return false
	}
	words := strings.Fields(head)
	if len(words) == 0 {
		return false
	}
	model, words := composer.CodexFooterModel(words)
	modelLike := isASCIIAlnum(model[0]) && allModelBytes(model)
	rest = strings.TrimSpace(rest)
	return modelLike && len(words) <= 2 &&
		(strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, "~") || strings.Contains(rest, "Context") || strings.Contains(rest, "% left"))
}

func isASCIIAlnum(c byte) bool {
	return ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

func allModelBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !isASCIIAlnum(c) && c != '-' && c != '.' && c != '_' {
			return false
		}
	}
	return true
}

func numberPrefix(s string) string {
	n := 0
	for n < len(s) && (('0' <= s[n] && s[n] <= '9') || s[n] == '.') {
		n++
	}
	return s[:n]
}

func contextPct(row string) *float64 {
	_, after, ok := strings.Cut(row, "Context ")
	if !ok {
		return nil
	}
	n := numberPrefix(after)
	if !strings.HasPrefix(after[len(n):], "%") {
		return nil
	}
	v, err := strconv.ParseFloat(n, 64)
	if err != nil || v < 0 || v > 100 {
		return nil
	}
	return &v
}

func ParseStatusQuota(screen string) (quota.CodexStatusQuota, bool) {
	footer, ok := ParseFooter(screen)
	if !ok {
		return quota.CodexStatusQuota{}, false
	}
	q := quota.CodexStatusQuota{
		FiveHourLeft: pctAfter(footer.Line, "5h"),
		WeeklyLeft:   pctAfter(footer.Line, "weekly"),
	}
	return q, q.FiveHourLeft != nil || q.WeeklyLeft != nil
}

func pctAfter(line, label string) *float64 {
	words := strings.Fields(line)
	for i := 0; i < len(words); i++ {
		if !strings.EqualFold(words[i], label) {
			continue
		}
		if i+1 >= len(words) {
			return nil
		}
		raw := words[i+1]
		n := numberPrefix(raw)
		if !strings.HasPrefix(raw[len(n):], "%") {
			continue
		}
		v, err := strconv.ParseFloat(n, 64)
		if err == nil && v >= 0 && v <= 100 {
			return &v
		}
	}
	return nil
}
