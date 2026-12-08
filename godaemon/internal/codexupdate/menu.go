package codexupdate

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

func body(line string) string {
	var b strings.Builder
	for _, c := range line {
		if unicode.IsSpace(c) || strings.ContainsRune("│┃┌┐└┘─├┤┬┴┼╭╮╯╰▎▔", c) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(c)
		}
	}
	joined := strings.Join(strings.Fields(b.String()), " ")
	return strings.TrimLeftFunc(joined, func(c rune) bool {
		return !unicode.IsLetter(c) && !unicode.IsNumber(c)
	})
}

func lower(s string) string {
	return strings.ToLower(s)
}

func cursorish(line string) bool {
	trimmed := strings.TrimLeftFunc(line, unicode.IsSpace)
	return strings.HasPrefix(trimmed, ">") || strings.HasPrefix(trimmed, "›") || strings.HasPrefix(trimmed, "❯")
}

func pressEnterFooterLines(raw []string) (int, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	last := raw[len(raw)-1]
	if !cursorish(last) && lower(body(last)) == "press enter to continue" {
		return 1, true
	}
	if len(raw) >= 2 {
		prev := raw[len(raw)-2]
		if !cursorish(prev) && !cursorish(last) && lower(body(prev))+" "+lower(body(last)) == "press enter to continue" {
			return 2, true
		}
	}
	return 0, false
}

type choice struct {
	at     int
	text   string
	cursor bool
	quoted bool
}

func UpdateMenuOpen(screen string) bool {
	const tailLines = 16
	var raw []string
	for _, l := range composer.Lines(screen) {
		if strings.TrimSpace(l) != "" {
			raw = append(raw, l)
		}
	}
	footerLines, ok := pressEnterFooterLines(raw)
	if !ok {
		return false
	}
	start := max(len(raw)-tailLines, 0)
	var choices []choice
	for i := start; i < len(raw)-footerLines; i++ {
		line := raw[i]
		normalized := lower(body(line))
		digits := normalized[:len(normalized)-len(strings.TrimLeft(normalized, "0123456789"))]
		if digits == "" || len(digits) > 2 {
			continue
		}
		rest, found := strings.CutPrefix(normalized[len(digits):], ".")
		if !found {
			continue
		}
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
		if rest == "" {
			continue
		}
		n, err := strconv.Atoi(digits)
		if err != nil {
			continue
		}
		trimmed := strings.TrimLeftFunc(line, unicode.IsSpace)
		choices = append(choices, choice{
			at:     i,
			text:   strconv.Itoa(n) + ". " + rest,
			cursor: strings.HasPrefix(trimmed, "›") || strings.HasPrefix(trimmed, "❯"),
			quoted: strings.HasPrefix(trimmed, ">"),
		})
	}
	if len(choices) == 0 {
		return false
	}
	latest := choices[len(choices)-1]
	if latest.quoted || len(raw)-footerLines-latest.at != 1 {
		return false
	}
	if len(choices) < 2 {
		return false
	}
	prev := choices[len(choices)-2]
	pairIs23 := !prev.quoted && !latest.quoted && strings.HasPrefix(prev.text, "2. skip") && strings.HasPrefix(latest.text, "3. skip until next version")
	pairIs12 := !prev.quoted && !latest.quoted && strings.HasPrefix(prev.text, "1. update now") && strings.HasPrefix(latest.text, "2. skip")
	if !pairIs23 && !pairIs12 {
		return false
	}
	fullMenu := pairIs23 && len(choices) >= 3 && !choices[len(choices)-3].quoted && strings.HasPrefix(choices[len(choices)-3].text, "1. update now")
	firstAt := prev.at
	if fullMenu {
		firstAt = choices[len(choices)-3].at
	}
	if fullMenu || pairIs23 {
		return true
	}
	cursorCount := 0
	for _, c := range choices[len(choices)-2:] {
		if c.cursor {
			cursorCount++
		}
	}
	if cursorCount != 1 {
		return false
	}
	for _, line := range raw[start:firstAt] {
		if !strings.HasPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), ">") && strings.HasPrefix(lower(body(line)), "update available") {
			return true
		}
	}
	return false
}
