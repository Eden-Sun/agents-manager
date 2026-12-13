package delivery

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

func EchoMarkers(kind string) []string {
	switch kind {
	case "claude", kinds.MuseClaude:
		return []string{"❯ ", "> "}
	case "grok", "muse":
		return []string{"❯ "}
	case "codex":
		return []string{"› "}
	case "agy":
		return []string{"> "}
	}
	return nil
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func between(u rune, lo, hi rune) bool { return u >= lo && u <= hi }

func uncertainChar(c rune) bool {
	return unicode.IsControl(c) ||
		between(c, 0x200B, 0x200F) || between(c, 0x2028, 0x202E) || between(c, 0x2060, 0x206F) || c == 0xFEFF ||
		between(c, 0xFE00, 0xFE0F) || between(c, 0xE0100, 0xE01EF) ||
		between(c, 0x0300, 0x036F) || between(c, 0x0483, 0x0489) || between(c, 0x0591, 0x05BD) ||
		between(c, 0x0610, 0x061A) || between(c, 0x064B, 0x065F) ||
		between(c, 0x1AB0, 0x1AFF) || between(c, 0x1DC0, 0x1DFF) || between(c, 0x20D0, 0x20FF) || between(c, 0xFE20, 0xFE2F) ||
		between(c, 0x3099, 0x309A)
}

func maxCols(text string) int {
	n := 0
	for _, c := range text {
		if c < 0x80 {
			n++
		} else {
			n += 2
		}
	}
	return n
}

func ProvableByEchoRow(text string, markerCols int, paneCols *uint32) bool {
	if paneCols == nil || text == "" || strings.ContainsAny(text, "\n\r") || text != strings.TrimSpace(text) ||
		strings.ContainsFunc(text, uncertainChar) {
		return false
	}
	return markerCols+maxCols(text)+rowSafetyCols <= int(*paneCols)
}

func EchoNeedle(text string) (string, bool) {
	if utf8.RuneCountInString(text) > FoldedPasteChars || strings.Count(text, "\n") > FoldedPasteNewlines {
		return "", false
	}
	first := rustLines(strings.TrimLeftFunc(text, unicode.IsSpace))
	if len(first) == 0 {
		return "", false
	}
	var b strings.Builder
	n := 0
	for _, c := range first[0] {
		if uncertainChar(c) || c == '\t' || n >= EchoNeedleChars {
			break
		}
		b.WriteRune(c)
		n++
	}
	needle := strings.TrimRightFunc(b.String(), unicode.IsSpace)
	visible := 0
	for _, c := range needle {
		if !unicode.IsSpace(c) {
			visible++
		}
	}
	if visible < EchoNeedleMinChars {
		return "", false
	}
	return needle, true
}

func continuationRow(row string) bool {
	rest, ok := strings.CutPrefix(row, "  ")
	if !ok || strings.TrimSpace(rest) == "" {
		return false
	}
	first, _ := utf8.DecodeRuneInString(strings.TrimLeftFunc(row, unicode.IsSpace))
	return !strings.ContainsRune("⏺✻⎿●─│", first)
}

func EchoRowHits(kind, screen, text string) int {
	lines := rustLines(screen)
	end := len(lines)
	if idx, ok := composer.ComposerRowIdx(kind, lines); ok {
		end = idx
	}
	markers := EchoMarkers(kind)
	hits := 0
	for i := 0; i < end; i++ {
		row := strings.TrimRightFunc(lines[i], unicode.IsSpace)
		exact := false
		if kind == "grok" {
			plain := composer.StripGrokDecor(strings.TrimLeftFunc(row, unicode.IsSpace))
			for _, m := range markers {
				if rest, ok := strings.CutPrefix(plain, m); ok && rest == text {
					exact = true
				}
			}
		} else {
			for _, m := range markers {
				if rest, ok := strings.CutPrefix(row, m); ok && rest == text {
					exact = true
				}
			}
		}
		continued := i+1 < end && continuationRow(lines[i+1])
		if exact && !continued {
			hits++
		}
	}
	return hits
}
