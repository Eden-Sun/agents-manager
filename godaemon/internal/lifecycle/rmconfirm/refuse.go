package rmconfirm

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

const hole = '\x00'

func Approvable(rm tuiprompts.DangerousRm) bool {
	return rm.YesNoOnYes && !rm.CommandTruncated && rm.CommandRows == 1 && Refusal(rm.Command) == ""
}

func Refusal(command string) string {
	command = strings.TrimSpace(command)
	if command == "" {
		return "no command on screen"
	}
	if strings.ContainsAny(command, "\n\r…") || strings.ContainsRune(command, hole) {
		return "command is not shown whole on one line"
	}
	words, ok := split(command)
	if !ok {
		return "command is not one plain rm"
	}
	if len(words) == 0 || words[0] != "rm" {
		return "command is not one plain rm"
	}
	targets, flags := 0, true
	for _, w := range words[1:] {
		if flags && w == "--" {
			flags = false
			continue
		}
		if flags && strings.HasPrefix(w, "-") {
			if strings.ContainsRune(w, hole) {
				return "option is not literal"
			}
			continue
		}
		targets++
		if !safeTarget(w) {
			return "target could become / or the home directory: " + strings.ReplaceAll(w, string(hole), "")
		}
	}
	if targets == 0 {
		return "no target"
	}
	return ""
}

func split(command string) ([]string, bool) {
	var words []string
	var cur strings.Builder
	open := false
	flush := func() {
		if open {
			words = append(words, cur.String())
			cur.Reset()
			open = false
		}
	}
	r := []rune(command)
	expand := func(i int) (int, bool) {
		if i+1 >= len(r) {
			return 0, false
		}
		switch c := r[i+1]; {
		case c == '(':
			end, ok := closing(r, i+2)
			return end, ok
		case c == '{':
			for j := i + 2; j < len(r); j++ {
				if r[j] == '}' {
					return j + 1, true
				}
				if strings.ContainsRune("$`\"'\\", r[j]) {
					return 0, false
				}
			}
			return 0, false
		case c == '_' || isAlnum(c):
			j := i + 1
			for j < len(r) && (r[j] == '_' || isAlnum(r[j])) {
				j++
			}
			return j, true
		case strings.ContainsRune("@*#?!$-", c):
			return i + 2, true
		}
		return 0, false
	}
	for i := 0; i < len(r); {
		c := r[i]
		switch {
		case c == ' ' || c == '\t':
			flush()
			i++
		case c == '\'':
			end := i + 1
			for end < len(r) && r[end] != '\'' {
				end++
			}
			if end >= len(r) {
				return nil, false
			}
			cur.WriteString(string(r[i+1 : end]))
			open = true
			i = end + 1
		case c == '"':
			open = true
			i++
			for {
				if i >= len(r) {
					return nil, false
				}
				if r[i] == '"' {
					i++
					break
				}
				switch r[i] {
				case '\\', '`':
					return nil, false
				case '$':
					end, ok := expand(i)
					if !ok {
						return nil, false
					}
					cur.WriteRune(hole)
					i = end
				default:
					cur.WriteRune(r[i])
					i++
				}
			}
		case c == '$':
			end, ok := expand(i)
			if !ok {
				return nil, false
			}
			cur.WriteRune(hole)
			open = true
			i = end
		case c == '`':
			end := i + 1
			for end < len(r) && r[end] != '`' {
				end++
			}
			if end >= len(r) {
				return nil, false
			}
			cur.WriteRune(hole)
			open = true
			i = end + 1
		case strings.ContainsRune(";|&<>(){}\\!#=", c):
			return nil, false
		default:
			cur.WriteRune(c)
			open = true
			i++
		}
	}
	flush()
	return words, true
}

func closing(r []rune, i int) (int, bool) {
	depth := 1
	for i < len(r) {
		switch c := r[i]; c {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i + 1, true
			}
		case '\'', '"', '`':
			j := i + 1
			for j < len(r) && r[j] != c {
				if r[j] == '\\' {
					return 0, false
				}
				j++
			}
			if j >= len(r) {
				return 0, false
			}
			i = j
		case '\\':
			return 0, false
		}
		i++
	}
	return 0, false
}

func isAlnum(c rune) bool {
	return ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

func literal(part string) bool {
	return part != "" && part != "." && part != ".." && !strings.ContainsAny(part, string(hole)+"*?[]~")
}

func safeTarget(word string) bool {
	parts := strings.Split(word, "/")
	for _, p := range parts {
		if p == ".." {
			return false
		}
	}
	need := 1
	first := parts[0]
	switch {
	case first == "~" || first == "" || strings.Trim(first, string(hole)) == "" && len(first) > 0:
		need = 2
		parts = parts[1:]
	case strings.HasPrefix(first, "~") || strings.ContainsRune(first, hole):
		return false
	}
	var kept []string
	for _, p := range parts {
		if p != "." {
			kept = append(kept, p)
		}
	}
	parts = kept
	if need == 2 && first != "~" {
		switch {
		case len(parts) >= 2 && (parts[0] == "home" || parts[0] == "Users") && literal(parts[1]):
			parts = parts[2:]
		case len(parts) >= 1 && parts[0] == "root":
			parts = parts[1:]
		}
	}
	n := 0
	for n < len(parts) && literal(parts[n]) {
		n++
	}
	return n >= need
}
