package tuiprompts

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
)

const (
	usageLimitTitle        = "what do you want to do?"
	usageLimitStopAndWait  = "stop and wait for limit to reset"
	usageLimitSubtitleMax  = 3
	usageLimitDescribedCol = 3
)

var usageLimitExactOptions = []string{
	usageLimitStopAndWait, "don’t continue automatically", "upgrade your plan", "ask your admin for more usage",
}

var usageLimitPrefixOptions = []string{
	"wait here, then continue automatically", "request more usage", "request usage credits",
	"add funds to continue with usage credits", "switch to ",
}

type UsageLimitMenu struct{ OnStopAndWait bool }

func unframed(line string) string {
	return strings.TrimRight(strings.TrimLeft(line, "│┃▎"), " \t│┃")
}

func indentOf(line string) int {
	return len(line) - len(strings.TrimLeft(line, " "))
}

func isMenuProse(line string) bool {
	r, _ := utf8.DecodeRuneInString(strings.TrimSpace(line))
	return r != claude.NoticeMark && !strings.ContainsRune("⏺●⎿✻❯›>─━╌▔╭╰│", r)
}

func knownUsageLimitOption(label string) bool {
	for _, o := range usageLimitExactOptions {
		if label == o {
			return true
		}
	}
	for _, o := range usageLimitPrefixOptions {
		if strings.HasPrefix(label, o) {
			return true
		}
	}
	return false
}

func usageLimitOption(line string) (n int, cursor bool, label string, ok bool) {
	if n, cursor, ok = menuRow(line); !ok {
		return 0, false, "", false
	}
	_, rest, ok := strings.Cut(line, ". ")
	if !ok {
		return 0, false, "", false
	}
	label = strings.Map(lowerASCII, strings.TrimFunc(rest, func(c rune) bool { return unicode.IsSpace(c) || c == '│' || c == '┃' }))
	return n, cursor, label, true
}

func ParseUsageLimitMenu(screen string) (UsageLimitMenu, bool) {
	lines := splitLines(screen)
	title := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Map(lowerASCII, strings.TrimSpace(unframed(lines[i]))) == usageLimitTitle {
			title = i
			break
		}
	}
	if title < 0 {
		return UsageLimitMenu{}, false
	}
	titleIndent := indentOf(unframed(lines[title]))
	var rows, cursors, subtitles int
	var stopSeen, onStop, footer bool
	for _, raw := range lines[title+1:] {
		line := unframed(raw)
		if strings.TrimSpace(line) == "" {
			continue
		}
		if n, cursor, label, ok := usageLimitOption(line); ok && !footer {
			if n != rows+1 || !knownUsageLimitOption(label) {
				return UsageLimitMenu{}, false
			}
			rows++
			if cursor {
				cursors++
			}
			if label == usageLimitStopAndWait {
				stopSeen, onStop = true, cursor
			}
			continue
		}
		norm := normLine(line)
		switch {
		case rows > 0 && (strings.Contains(norm, "esc to cancel") || strings.Contains(norm, "enter to confirm")):
			footer = true
		case footer || !isMenuProse(line):
			return UsageLimitMenu{}, false
		case rows == 0 && indentOf(line) >= titleIndent && subtitles < usageLimitSubtitleMax:
			subtitles++
		case rows > 0 && indentOf(line) >= usageLimitDescribedCol:
		default:
			return UsageLimitMenu{}, false
		}
	}
	if rows < 2 || !stopSeen || cursors != 1 {
		return UsageLimitMenu{}, false
	}
	return UsageLimitMenu{OnStopAndWait: onStop}, true
}
