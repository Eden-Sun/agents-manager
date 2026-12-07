package herdr

import (
	"log/slog"
	"strings"
	"unicode"
)

const (
	MaxCommandBytes = 900
	sendTextChunk   = 1000
	trimMark        = "…（後略）"
)

func FoldNewlines(arg string) string {
	if !strings.ContainsFunc(arg, unicode.IsControl) {
		return arg
	}
	var lines []string
	for _, line := range strings.Split(arg, "\n") {
		folded := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, line)
		if t := strings.TrimSpace(folded); t != "" {
			lines = append(lines, t)
		}
	}
	return strings.Join(lines, " ")
}

func isCharBoundary(s string, i int) bool {
	return i == 0 || i == len(s) || s[i]&0xC0 != 0x80
}

func FitCommandLine(args []string) []string {
	total := func() int {
		n := 0
		for _, s := range args {
			n += len(s) + 3
		}
		return n
	}
	for total() > MaxCommandBytes && len(args) > 0 {
		longest := 0
		for j := range args {
			if len(args[j]) >= len(args[longest]) {
				longest = j
			}
		}
		keep := len(args[longest]) - (total() - MaxCommandBytes + len(trimMark))
		if keep < 40 {
			break
		}
		cut := keep
		for !isCharBoundary(args[longest], cut) {
			cut--
		}
		trimmed := args[longest][:cut] + trimMark
		if len(trimmed) >= len(args[longest]) {
			break
		}
		flag := ""
		if longest > 0 && len(args[longest-1]) <= 64 {
			flag = args[longest-1]
		}
		slog.Error("trimming an over-long agent argument; the agent will see a truncated value", "arg", longest, "flag", flag, "from", len(args[longest]), "to", len(trimmed))
		args[longest] = trimmed
	}
	return args
}

func SplitPaste(text string, max int) []string {
	var out []string
	start := 0
	for lineStart := 0; lineStart < len(text); {
		lineEnd := len(text)
		if nl := strings.IndexByte(text[lineStart:], '\n'); nl >= 0 {
			lineEnd = lineStart + nl + 1
		}
		for lineEnd-start > max {
			if lineStart > start {
				out = append(out, text[start:lineStart])
				start = lineStart
				continue
			}
			cut := start + max
			for !isCharBoundary(text, cut) {
				cut--
			}
			out = append(out, text[start:cut])
			start = cut
		}
		lineStart = lineEnd
	}
	if start < len(text) {
		out = append(out, text[start:])
	}
	return out
}
