package screen

import (
	"strings"
	"unicode"
)

const composerRules = "│┃╭╮╰╯─━▔"

func ComposerIsIdle(lines []string) bool {
	for _, l := range lines {
		if composerCursorOnly(l) {
			return true
		}
	}
	return false
}

func composerCursorOnly(line string) bool {
	var first rune
	n := 0
	for _, c := range line {
		if unicode.IsSpace(c) || strings.ContainsRune(composerRules, c) {
			continue
		}
		if n == 0 {
			first = c
		}
		n++
		if n > 1 {
			return false
		}
	}
	return n == 1 && (first == '❯' || first == '›')
}
