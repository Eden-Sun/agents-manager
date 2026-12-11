package claudelive

import (
	"strings"
	"unicode"
)

const CLIDefaultEffort = "default"

type Switch struct {
	Model  *string
	Effort *string
}

func (s Switch) IsZero() bool { return s.Model == nil && s.Effort == nil }

func Parse(screen string) Switch {
	var s Switch
	afterSlash := false
	for _, line := range lines(screen) {
		if rest, ok := strings.CutPrefix(line, "❯"); ok {
			cmd := ""
			if f := strings.Fields(rest); len(f) > 0 {
				cmd = f[0]
			}
			afterSlash = cmd == "/model" || cmd == "/effort"
			continue
		}
		if strings.HasPrefix(line, "⏺") || strings.HasPrefix(line, "●") {
			afterSlash = false
			continue
		}
		rest, ok := strings.CutPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "⎿")
		if !ok {
			continue
		}
		wasSlash := afterSlash
		afterSlash = false
		if !wasSlash {
			continue
		}
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
		if name, ok := strings.CutPrefix(rest, "Set model to "); ok {
			name, _, _ = strings.Cut(name, " and saved")
			name, _, _ = strings.Cut(name, " (")
			if id, ok := modelID(strings.TrimSpace(name)); ok {
				s.Model = &id
			}
		} else if level, ok := strings.CutPrefix(rest, "Set effort level to "); ok {
			n := 0
			for n < len(level) && isASCIIAlpha(level[n]) {
				n++
			}
			if n > 0 {
				e := asciiLower(level[:n])
				s.Effort = &e
			}
		} else if t := strings.TrimRightFunc(rest, unicode.IsSpace); t == "Effort level set to auto" || t == "Effort level set to auto (this session only)" {
			e := CLIDefaultEffort
			s.Effort = &e
		}
	}
	return s
}

func modelID(display string) (string, bool) {
	f := strings.Fields(display)
	if len(f) < 2 {
		return "", false
	}
	family := asciiLower(f[0])
	switch family {
	case "opus", "sonnet", "haiku", "fable":
	default:
		return "", false
	}
	for i := 0; i < len(f[1]); i++ {
		if c := f[1][i]; c != '.' && (c < '0' || c > '9') {
			return "", false
		}
	}
	return "claude-" + family + "-" + strings.ReplaceAll(f[1], ".", "-"), true
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func isASCIIAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func lines(s string) []string {
	if s == "" {
		return nil
	}
	out := strings.Split(s, "\n")
	if out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	for i, l := range out {
		out[i] = strings.TrimSuffix(l, "\r")
	}
	return out
}
