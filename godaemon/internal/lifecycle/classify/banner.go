package classify

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
)

const (
	tailLines      = 30
	bannerMaxChars = 300
	contentBlocked = "OpenAI 資安過濾擋掉了這次回覆，請改寫請求、避開觸發的內容後重送（This content can’t be shown）"
)

func IsQuotaExhaustion(detail string) bool {
	for _, l := range lines(detail) {
		if exhaustionLine(l) {
			return true
		}
	}
	return false
}

func exhaustionLine(line string) bool {
	s := bannerStart(line)
	if bannerShape(s) {
		return true
	}
	nested, ok := afterResourceExhausted(s)
	return ok && bannerShape(bannerStart(nested))
}

func bannerShape(s string) bool {
	s = strings.ReplaceAll(asciiLower(s), "’", "'")
	code := func(w string) bool {
		return w == "usage_limit" || w == "usage_limit_reached" || w == "usage_limit_exceeded"
	}
	if code(strings.TrimRight(s, ".")) {
		return true
	}
	if strings.HasPrefix(s, "{") {
		for _, w := range strings.FieldsFunc(s, func(r rune) bool { return !(isASCIIAlnum(r) || r == '_') }) {
			if code(w) {
				return true
			}
		}
	}
	if utf8.RuneCountInString(s) > bannerMaxChars {
		return false
	}
	return agyLine(s) || isQuotaLimitLower(s) || usageLimitBanner(s)
}

func usageLimitBanner(lower string) bool {
	rest, ok := strings.CutPrefix(lower, "claude usage limit reached")
	if !ok {
		rest, ok = strings.CutPrefix(lower, "usage limit reached")
	}
	if ok {
		return bannerTail(strings.TrimPrefix(rest, " again"))
	}
	for _, p := range []string{"you've hit your usage limit", "you've reached your usage limit"} {
		if rest, ok := strings.CutPrefix(lower, p); ok {
			return bannerTail(rest)
		}
	}
	return false
}

func bannerStart(line string) string {
	s := strings.TrimLeftFunc(line, func(r rune) bool {
		return unicode.IsSpace(r) || r == claude.NoticeMark || strings.ContainsRune("⏺■•⎿⚠│┃>›❯", r)
	})
	for _, prefix := range []string{"api error:", "error:"} {
		if len(s) >= len(prefix) && asciiLower(s[:len(prefix)]) == prefix {
			return strings.TrimLeftFunc(s[len(prefix):], unicode.IsSpace)
		}
	}
	return s
}

func RetryStatusRow(line string) (string, bool) {
	glyph, size := utf8.DecodeRuneInString(line)
	if line == "" || !claude.IsSpinnerGlyph(glyph) {
		return "", false
	}
	body, ok := strings.CutPrefix(line[size:], " ")
	if !ok {
		return "", false
	}
	code, _, ok := strings.Cut(body, " ")
	if !ok {
		return "", false
	}
	status := len(code) == 3 && (code[0] == '4' || code[0] == '5') && allASCIIDigits(code)
	retryIn := false
	if _, tail, ok := strings.Cut(body, "retrying in "); ok {
		retryIn = startsWithASCIIDigit(tail)
	}
	attempt := false
	if i := strings.LastIndex(body, "attempt "); i >= 0 {
		if n, m, ok := strings.Cut(body[i+len("attempt "):], "/"); ok {
			attempt = n != "" && allASCIIDigits(n) && startsWithASCIIDigit(m)
		}
	}
	if status && retryIn && attempt {
		return body, true
	}
	return "", false
}

func allASCIIDigits(s string) bool {
	for _, c := range s {
		if !isASCIIDigit(c) {
			return false
		}
	}
	return true
}

func startsWithASCIIDigit(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return s != "" && isASCIIDigit(r)
}

func undecorated(line string) string {
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "│┃"))
}

func bodyOf(s string) string {
	if s == "" {
		return s
	}
	r, size := utf8.DecodeRuneInString(s)
	if !(unicode.IsLetter(r) || unicode.IsNumber(r)) && r != '❯' && r != '›' {
		return strings.TrimLeftFunc(s[size:], unicode.IsSpace)
	}
	return s
}

func codexJSONError(line string) (string, bool) {
	if !strings.HasPrefix(line, "■") {
		return "", false
	}
	body, ok := strings.CutPrefix(undecorated(line), "■")
	if !ok {
		return "", false
	}
	body = strings.TrimSpace(body)
	if !strings.HasPrefix(body, "{") {
		return "", false
	}
	v, ok := parseValue(body)
	if !ok {
		return "", false
	}
	message, ok := str(pointer(v, "error", "message"))
	if !ok {
		return "", false
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return "", false
	}
	var parts []string
	if status, ok := u64(member(v, "status")); ok {
		parts = append(parts, strconv.FormatUint(status, 10))
	}
	if kind, ok := str(pointer(v, "error", "type")); ok {
		parts = append(parts, kind)
	}
	head := strings.Join(parts, " ")
	if head == "" {
		return "API 拒絕這次請求：" + message, true
	}
	return "API 拒絕這次請求（" + head + "）：" + message, true
}

func isModelAtCapacity(line string) bool {
	return strings.HasPrefix(line, "■") && strings.HasPrefix(asciiLower(bodyOf(undecorated(line))), "selected model is at capacity")
}

func isContentBlocked(line string) bool {
	rest, ok := strings.CutPrefix(line, "ⓘ")
	if !ok {
		return false
	}
	body := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(rest)), "’", "'")
	return strings.HasPrefix(body, "this content can't be shown")
}

func isContentBlockedDetail(ls []string, at int) bool {
	indented := func(l string) bool {
		return strings.HasPrefix(l, " ") && strings.TrimSpace(l) != ""
	}
	if !indented(ls[at]) {
		return false
	}
	i := at
	for range 8 {
		if i == 0 {
			return false
		}
		prev := i - 1
		if isContentBlocked(ls[prev]) {
			return true
		}
		if !indented(ls[prev]) {
			return false
		}
		i = prev
	}
	return false
}

func agyBannerAt(ls []string, i int) (string, bool) {
	text := stripWarning(undecorated(ls[i]))
	if agyLine(asciiLower(text)) {
		return text, true
	}
	if i == 0 {
		return "", false
	}
	head := stripWarning(undecorated(ls[i-1]))
	headLower := asciiLower(head)
	waiting := agyLine(headLower) && strings.HasSuffix(strings.TrimRightFunc(headLower, unicode.IsSpace), "resets in")
	durationOnly := strings.TrimRight(text, ".")
	pure := durationOnly != "" && strings.IndexFunc(durationOnly, func(r rune) bool {
		return !(isASCIIAlnum(r) || unicode.IsSpace(r))
	}) < 0
	if !waiting || !pure {
		return "", false
	}
	if _, ok := resetSeconds(durationOnly); !ok {
		return "", false
	}
	return head + " " + text, true
}

func isChrome(s string) bool {
	return s == "" ||
		s == "❯" ||
		s == "›" ||
		screen.IsCodexIdlePrompt(s) ||
		screen.IsNoise(s) ||
		capture.IsActivityShape(s) ||
		strings.Contains(s, "Update installed") ||
		isTokenCount(s) ||
		s == ">" || strings.HasPrefix(s, "Error ID:") || strings.Contains(s, "? for shortcuts") ||
		isAgyUpsell(s)
}

func isAgyUpsell(s string) bool {
	return strings.HasPrefix(s, "https://antigravity.google/") || (strings.HasPrefix(s, "Upgrade to AI ") && strings.HasSuffix(s, ":"))
}

func agyQuotaMenuTop(ls []string) int {
	for i := len(ls) - 1; i >= 0; i-- {
		if strings.Join(strings.Fields(asciiLower(undecorated(ls[i]))), " ") == "antigravity cli quota limit reached" {
			return i
		}
	}
	return len(ls)
}

func APIErrorLine(screenText string) (string, bool) {
	ls := lines(screenText)
	if agyscreen.QuotaMenuOpen(screenText) {
		ls = ls[:agyQuotaMenuTop(ls)]
	}
	start := max(0, len(ls)-tailLines)
	top, bottom, hasSurvey := agyscreen.FeedbackSurveySpan(screenText)
	for i := len(ls) - 1; i >= start; i-- {
		if hasSurvey && i >= top && i <= bottom {
			continue
		}
		raw := undecorated(ls[i])
		body := bodyOf(raw)
		if isAPIError(body) {
			return body, true
		}
		if isModelAtCapacity(ls[i]) {
			return modelAtCapacity, true
		}
		if reason, ok := codexJSONError(ls[i]); ok {
			return reason, true
		}
		if isContentBlocked(ls[i]) || isContentBlockedDetail(ls, i) {
			return contentBlocked, true
		}
		if banner, ok := agyBannerAt(ls, i); ok {
			return banner, true
		}
		if !isChrome(raw) {
			return "", false
		}
	}
	return "", false
}
