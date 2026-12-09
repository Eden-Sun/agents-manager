package screen

import (
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
)

var codexBannerHints = [...]string{
	"Press a number to choose · esc to dismiss · type to continue",
	"Press a number to choose",
	"esc to dismiss · type to continue",
}

func codexInlineBanner(lines []string) (lo, hi int, ok bool) {
	blank := func(i int) bool { return strings.TrimSpace(lines[i]) == "" }
	composer := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "›") {
			composer = i
			break
		}
	}
	if composer < 0 {
		return 0, 0, false
	}
	i := composer
	for i > 0 && blank(i-1) {
		i--
	}
	hintEnd := i
	for i > 0 && !blank(i-1) && strings.HasPrefix(lines[i-1], "  ") {
		i--
	}
	if i == hintEnd || hintEnd-i > 3 {
		return 0, 0, false
	}
	hint := strings.Join(strings.Fields(strings.Join(lines[i:hintEnd], " ")), " ")
	hintIdx := -1
	for k, h := range codexBannerHints {
		if h == hint {
			hintIdx = k
			break
		}
	}
	if hintIdx < 0 {
		return 0, 0, false
	}
	withActions := hintIdx != 2
	if i == 0 || !blank(i-1) {
		return 0, 0, false
	}
	i--
	if withActions {
		last := i
		for i > 0 {
			if _, isAction := codexBannerAction(lines[i-1]); !isAction {
				break
			}
			i--
		}
		var numbers []uint32
		selected := 0
		for _, l := range lines[i:last] {
			if n, isAction := codexBannerAction(l); isAction {
				numbers = append(numbers, n)
			}
			if strings.HasPrefix(l, "›") {
				selected++
			}
		}
		if len(numbers) == 0 {
			return 0, 0, false
		}
		for k, n := range numbers {
			if n != uint32(k+1) {
				return 0, 0, false
			}
		}
		if selected != 1 {
			return 0, 0, false
		}
		if i > 0 && blank(i-1) {
			i--
		}
	}
	headerEnd := i
	for i > 0 && !blank(i-1) && strings.HasPrefix(lines[i-1], "  ") {
		i--
	}
	rows := headerEnd - i
	if rows == 0 || rows > 8 || (i > 0 && !blank(i-1)) {
		return 0, 0, false
	}
	return i, composer, true
}

func codexBannerAction(l string) (uint32, bool) {
	body, ok := strings.CutPrefix(l, "› ")
	if !ok {
		body, ok = strings.CutPrefix(l, "  ")
		if !ok {
			return 0, false
		}
	}
	n, label, found := strings.Cut(body, ". ")
	if !found || strings.TrimSpace(label) == "" || len(n) > 2 {
		return 0, false
	}
	v, ok := parseRustU32(n)
	return v, ok
}

func parseRustU32(s string) (uint32, bool) {
	v, err := strconv.ParseUint(strings.TrimPrefix(s, "+"), 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(v), true
}

func IsCodexDuration(d string) bool {
	parts := strings.Split(d, " ")
	if len(parts) > 3 {
		return false
	}
	for _, p := range parts {
		if len(p) < 2 {
			return false
		}
		unit := p[len(p)-1]
		if unit != 'h' && unit != 'm' && unit != 's' {
			return false
		}
		if !isAllASCIIDigits(p[:len(p)-1]) {
			return false
		}
	}
	return true
}

func IsCodexCompletionLine(s string) bool {
	s = strings.TrimSpace(s)
	rest := s
	if r, ok := strings.CutPrefix(s, "Worked for "); ok {
		if elapsed, clock, found := strings.Cut(r, " • "); found {
			return IsCodexDuration(elapsed) && isCodexDoneTime(clock)
		}
		elapsed, tail, _ := strings.Cut(r, " · ")
		if !IsCodexDuration(elapsed) {
			return false
		}
		if tail == "" {
			return true
		}
		rest = tail
	}
	when, ok := strings.CutPrefix(rest, "done ")
	if !ok {
		return false
	}
	head, _, _ := strings.Cut(when, " · ")
	return isCodexDoneTime(head)
}

func isCodexDoneTime(w string) bool {
	clock := w
	if date, c, found := strings.Cut(w, " at "); found {
		parts := strings.Split(date, " ")
		if len(parts) < 2 || len(parts) > 3 {
			return false
		}
		mon, day := parts[0], parts[1]
		dayOK := false
		if len(parts) == 2 {
			_, dayOK = parseRustU32(day)
		} else {
			d, comma := strings.CutSuffix(day, ",")
			y := parts[2]
			_, dayParsed := parseRustU32(d)
			_, yearParsed := parseRustU32(y)
			dayOK = comma && dayParsed && len(y) == 4 && yearParsed
		}
		if len(mon) != 3 {
			return false
		}
		if _, ok := claude.MonthNumToken(mon); !ok || !dayOK {
			return false
		}
		clock = c
	}
	hm, ampm, found := strings.Cut(clock, " ")
	if !found {
		return false
	}
	h, m, found := strings.Cut(hm, ":")
	if !found {
		return false
	}
	if ampm != "AM" && ampm != "PM" {
		return false
	}
	hv, ok := parseRustU32(h)
	if !ok || hv < 1 || hv > 12 {
		return false
	}
	if len(m) != 2 {
		return false
	}
	mv, ok := parseRustU32(m)
	return ok && mv < 60
}

func CodexInlineBanner(lines []string) (lo, hi int, ok bool) { return codexInlineBanner(lines) }
