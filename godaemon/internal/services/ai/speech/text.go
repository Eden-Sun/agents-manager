package speech

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const MaxChars = 2000

var (
	imageRe    = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`)
	linkRe     = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	urlRe      = regexp.MustCompile(`https?://\S+`)
	markRe     = regexp.MustCompile("\\*\\*|__|~~|`")
	leadRe     = regexp.MustCompile(`^\s*(#{1,6}\s+|>\s?|[-*+]\s+|\d+[.)]\s+)`)
	ruleRe     = regexp.MustCompile(`^\s*\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)*\|?\s*$|^\s*([-*_]\s*){3,}$`)
	htmlRe     = regexp.MustCompile(`</?[a-zA-Z][^>]*>`)
	sentenceRe = regexp.MustCompile(`[。！？!?.\n]`)
)

func Prepare(content string) (string, bool) {
	var out []string
	fence := ""
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		if ruleRe.MatchString(line) {
			continue
		}
		line = leadRe.ReplaceAllString(line, "")
		line = imageRe.ReplaceAllString(line, "")
		line = linkRe.ReplaceAllString(line, "$1")
		line = urlRe.ReplaceAllString(line, "")
		line = htmlRe.ReplaceAllString(line, "")
		line = markRe.ReplaceAllString(line, "")
		if line = cells(line); line != "" {
			out = append(out, line)
		}
	}
	return truncate(strings.Join(out, "\n"))
}

func cells(line string) string {
	var kept []string
	for _, cell := range strings.Split(line, "|") {
		if cell = strings.Join(strings.Fields(cell), " "); cell != "" {
			kept = append(kept, cell)
		}
	}
	return strings.Join(kept, "，")
}

func truncate(text string) (string, bool) {
	if utf8.RuneCountInString(text) <= MaxChars {
		return text, false
	}
	runes := []rune(text)[:MaxChars]
	cut := string(runes)
	tail := string(runes[MaxChars*3/4:])
	if locs := sentenceRe.FindAllStringIndex(tail, -1); len(locs) > 0 {
		cut = string(runes[:MaxChars*3/4]) + tail[:locs[len(locs)-1][1]]
	}
	return strings.TrimSpace(cut), true
}
