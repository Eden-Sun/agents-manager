package codexwarnings

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const (
	footerStart = "k keep & next"
	margin      = "  "
)

var headerRe = regexp.MustCompile(`^  Warnings · (\d+) of (\d+)( ·|$)`)

type page struct {
	index, total int
	body         []string
}

func (p page) full() bool {
	blanks := 0
	for i := len(p.body) - 1; i >= 0 && p.body[i] == ""; i-- {
		blanks++
	}
	return len(p.body) > 0 && blanks <= 1
}

func (p page) same(o page) bool {
	return p.index == o.index && p.total == o.total && slices.Equal(p.body, o.body)
}

func parsePage(screen string) (page, bool) {
	lines := composer.Lines(screen)
	for i := range lines {
		lines[i] = strings.TrimRight(composer.StripANSI(lines[i]), " ")
	}
	foot := len(lines) - 1
	for foot >= 0 && lines[foot] == "" {
		foot--
	}
	if foot < 0 || !strings.HasPrefix(strings.TrimSpace(lines[foot]), footerStart) {
		return page{}, false
	}
	for h := foot - 1; h >= 0; h-- {
		m := headerRe.FindStringSubmatch(lines[h])
		if m == nil {
			continue
		}
		index, err1 := strconv.Atoi(m[1])
		total, err2 := strconv.Atoi(m[2])
		if err1 != nil || err2 != nil || index < 1 || index > total || foot-h < 3 {
			return page{}, false
		}
		var body []string
		for _, l := range lines[h+2 : foot-1] {
			body = append(body, strings.TrimPrefix(l, margin))
		}
		return page{index: index, total: total, body: body}, true
	}
	return page{}, false
}

func joinWrapped(lines []string, width int) string {
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if width <= 0 {
		for _, l := range lines {
			width = max(width, utf8.RuneCountInString(l))
		}
	}
	var b strings.Builder
	for i, l := range lines {
		if i == 0 {
			b.WriteString(l)
			continue
		}
		prev := lines[i-1]
		words, before := strings.Fields(l), strings.Fields(prev)
		switch {
		case len(words) == 0 || len(before) == 0 || strings.HasPrefix(l, " "):
			b.WriteByte('\n')
		case utf8.RuneCountInString(prev)+1+utf8.RuneCountInString(words[0]) <= width:
			b.WriteByte('\n')
		case utf8.RuneCountInString(prev) >= width && utf8.RuneCountInString(before[len(before)-1])+utf8.RuneCountInString(words[0]) > width:
		default:
			b.WriteByte(' ')
		}
		b.WriteString(l)
	}
	return b.String()
}
