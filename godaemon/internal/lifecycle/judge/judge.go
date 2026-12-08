package judge

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	tailLines = 60
	tailChars = 6000
	Redacted  = "‹redacted›"
)

const (
	SuggestedBy    = "jev"
	SourceLabel    = "Jev 建議"
	SuggestionOnly = "只是建議，不會自動動作"
)

type Config struct {
	Enabled    bool
	Projects   []string
	MaxPerHour int64
	Model      string
}

type Skip int

const (
	SkipNone Skip = iota
	SkipDisabled
	SkipProjectNotListed
	SkipFuse
)

func Badge(probability *float64) string {
	if probability != nil {
		return "🤖 " + SourceLabel + "（TypeSafe 型別判斷，機率 " + Pct(*probability) + "，" + SuggestionOnly + "）"
	}
	return "🤖 " + SourceLabel + "（TypeSafe 型別判斷，" + SuggestionOnly + "）"
}

func Pct(p float64) string {
	return strconv.FormatInt(probPercent(p), 10) + "%"
}

func probPercent(p float64) int64 {
	return int64(math.Round(math.Max(0, math.Min(1, p)) * 100))
}

func Mark(payload map[string]any, probability *float64) map[string]any {
	if payload == nil {
		return nil
	}
	payload["suggested_by"] = SuggestedBy
	payload["source_label"] = SourceLabel
	payload["suggestion_only"] = true
	if probability != nil {
		payload["probability_pct"] = probPercent(*probability)
	}
	return payload
}

func Gate(cfg Config, projectID, projectLabel string, askedLastHour int64) Skip {
	if !cfg.Enabled {
		return SkipDisabled
	}
	listed := false
	for _, p := range cfg.Projects {
		if p == "*" || p == projectID || p == projectLabel {
			listed = true
			break
		}
	}
	if !listed {
		return SkipProjectNotListed
	}
	if askedLastHour >= cfg.MaxPerHour {
		return SkipFuse
	}
	return SkipNone
}

func RequestBody(model, kind, matched, screen string, composerIdle bool) map[string]any {
	return map[string]any{
		"model": model,
		"state": map[string]any{"agent": kind, "needle": matched, "composer_idle": composerIdle, "screen": screen},
		"questions": map[string]any{"is_live_ui": map[string]any{
			"type": "noul",
			"instructions": map[string]any{
				"question": "Is `needle` on this screen a live element drawn by the agent program's own interface that currently applies to the user?",
				"focus":    "Tell interface elements apart from content that merely contains the same words: source code, a diff, grep or cat output, test failure messages, an issue body, or the agent's own prose quoting the text. `needle` is a usage-limit notice. `composer_idle` true only means no modal dialog is blocking the input box; a usage-limit notice can still be live right above an idle input box.",
			},
			"criteria": map[string]any{
				"true":  "The interface itself is showing this notice, menu or dialog right now",
				"false": "The words appear inside printed or quoted content; the interface is not in that state",
			},
		}},
	}
}

func Tail(screen string) string {
	ls := lines(screen)
	from := len(ls) - tailLines
	if from < 0 {
		from = 0
	}
	out := Mask(strings.Join(ls[from:], "\n"))
	if utf8.RuneCountInString(out) > tailChars {
		r := []rune(out)
		out = string(r[len(r)-tailChars:])
	}
	return out
}

func Mask(text string) string {
	var out []string
	inPEM := false
	for _, line := range lines(text) {
		if strings.Contains(line, "-----BEGIN ") {
			inPEM = true
		}
		if inPEM {
			if strings.Contains(line, "-----END ") {
				inPEM = false
				out = append(out, Redacted)
			}
			continue
		}
		out = append(out, maskLine(line))
	}
	if inPEM {
		out = append(out, Redacted)
	}
	return strings.Join(out, "\n")
}

func lines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	last := parts[len(parts)-1]
	parts = parts[:len(parts)-1]
	for i, p := range parts {
		parts[i] = strings.TrimSuffix(p, "\r")
	}
	if last != "" {
		parts = append(parts, last)
	}
	return parts
}

func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			b[i] = c - ('a' - 'A')
		}
	}
	return string(b)
}

func isASCIIAlnum(c rune) bool {
	return ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

func isASCIIDigit(c rune) bool { return '0' <= c && c <= '9' }

func isASCIIAlpha(c rune) bool { return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') }
