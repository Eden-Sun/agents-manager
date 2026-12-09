package screen

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
)

const cursorWindowRunes = 400

func fnv1a(s string) uint64 {
	h := uint64(0xcbf29ce484222325)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 0x100000001b3
	}
	return h
}

func hexHash(s string) string {
	return strconv.FormatUint(fnv1a(s), 16)
}

func firstRunes(s string, n int) string {
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

func TailHash(text string) string {
	r := []rune(text)
	if len(r) > cursorWindowRunes {
		r = r[len(r)-cursorWindowRunes:]
	}
	return hexHash(string(r))
}

func SliceAfterCursor(text string, prevTailHash *string) string {
	if prevTailHash == nil {
		return text
	}
	chars := []rune(text)
	for end := len(chars); end >= 0; end-- {
		start := end - cursorWindowRunes
		if start < 0 {
			start = 0
		}
		if hexHash(string(chars[start:end])) == *prevTailHash {
			return string(chars[end:])
		}
	}
	return text
}

func SliceAfterSentEcho(kind, text string, sent []string) (string, bool) {
	echo, ok := composer.PromptEchoPrefix(kind)
	if !ok {
		return "", false
	}
	lines := composer.Lines(text)
	var heads []string
	for _, p := range sent {
		first := composer.Lines(strings.TrimSpace(p))
		if len(first) == 0 {
			continue
		}
		if h := strings.TrimSpace(first[0]); h != "" {
			heads = append(heads, h)
		}
	}
	type userRow struct {
		idx  int
		body string
	}
	var rows []userRow
	for i, l := range lines {
		rest, found := strings.CutPrefix(l, echo)
		if !found {
			continue
		}
		if b := strings.TrimSpace(rest); b != "" {
			rows = append(rows, userRow{i, b})
		}
	}
	if len(rows) == 0 {
		return "", false
	}
	last := rows[len(rows)-1]
	if !contains(heads, last.body) {
		return "", false
	}
	same := 0
	for _, r := range rows {
		if r.body == last.body {
			same++
		}
	}
	if same != 1 {
		return "", false
	}
	return strings.Join(lines[last.idx+1:], "\n"), true
}

func Fingerprint(text string) string {
	s := hexHash(text)
	if len(s) > 8 {
		s = s[:8]
	}
	return s
}

func IsSameOrNearlySameReply(a, b string) bool {
	aTrim := strings.TrimSpace(a)
	bTrim := strings.TrimSpace(b)
	if aTrim == "" || bTrim == "" {
		return false
	}
	if aTrim == bTrim {
		return true
	}
	if slicesEqual(strings.Fields(a), strings.Fields(b)) {
		return true
	}
	normA := normalizeAlnum(aTrim)
	normB := normalizeAlnum(bTrim)
	if normA == "" || normB == "" {
		return false
	}
	if normA == normB {
		return true
	}
	minLen := min(len(normA), len(normB))
	maxLen := max(len(normA), len(normB))
	if minLen >= 20 && minLen*10 >= maxLen*6 && (strings.Contains(normA, normB) || strings.Contains(normB, normA)) {
		return true
	}
	if maxLen <= 1000 {
		return lcaux.NearlySameReply(a, b)
	}
	return lcaux.NearlySameReply(
		firstRunes(a, lcaux.NearDuplicateMaxChars),
		firstRunes(b, lcaux.NearDuplicateMaxChars),
	)
}

func normalizeAlnum(s string) string {
	var b strings.Builder
	for _, r := range s {
		if l := unicode.ToLower(r); isAlphanumeric(l) {
			b.WriteRune(l)
		}
	}
	return b.String()
}

func isAlphanumeric(r rune) bool {
	return unicode.IsLetter(r) || unicode.Is(unicode.Nl, r) || unicode.Is(unicode.Other_Alphabetic, r) || unicode.IsNumber(r)
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func asciiLower(s string) string {
	return strings.Map(lowerASCII, s)
}
