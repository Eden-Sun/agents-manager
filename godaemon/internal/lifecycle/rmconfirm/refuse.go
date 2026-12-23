package rmconfirm

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

const (
	hole  = '\x00'
	solid = '\x01'
)

func Approvable(rm tuiprompts.DangerousRm) bool {
	return rm.YesNoOnYes && !rm.CommandTruncated && rm.CommandRows == 1 && Refusal(rm.Command) == ""
}

func Refusal(command string) string {
	command = strings.TrimSpace(command)
	if command == "" {
		return "no command on screen"
	}
	if strings.ContainsAny(command, "\r…"+string(hole)+string(solid)) {
		return "command is not shown whole"
	}
	words, ok := rmWords(command)
	if !ok {
		return "command is not one plain rm after literal assignments"
	}
	targets, flags := 0, true
	for _, w := range words[1:] {
		if flags && w == "--" {
			flags = false
			continue
		}
		if flags && strings.HasPrefix(w, "-") {
			if strings.ContainsAny(w, string(hole)+string(solid)) {
				return "option is not literal"
			}
			continue
		}
		targets++
		if !safeTarget(w) {
			return "target could become / or the home directory: " + strings.NewReplacer(string(hole), "", string(solid), "?").Replace(w)
		}
	}
	if targets == 0 {
		return "no target"
	}
	return ""
}

func isName(s string) bool {
	for i, c := range s {
		if c != '_' && !isAlnum(c) || i == 0 && '0' <= c && c <= '9' {
			return false
		}
	}
	return s != ""
}

func expansion(r []rune, i int) (end int, name string, kind rune, ok bool) {
	if i+1 >= len(r) {
		return 0, "", 0, false
	}
	switch c := r[i+1]; {
	case c == '(':
		end, ok = closing(r, i+2)
		return end, "", hole, ok
	case c == '{':
		for j := i + 2; j < len(r); j++ {
			if r[j] == '}' {
				body := string(r[i+2 : j])
				if isName(body) {
					return j + 1, body, hole, true
				}
				if v, _, found := strings.Cut(body, ":?"); found && isName(v) {
					return j + 1, "", solid, true
				}
				return j + 1, "", hole, true
			}
			if strings.ContainsRune("$`\"'\\{", r[j]) {
				return 0, "", 0, false
			}
		}
		return 0, "", 0, false
	case c == '_' || isAlnum(c):
		j := i + 1
		for j < len(r) && (r[j] == '_' || isAlnum(r[j])) {
			j++
		}
		return j, string(r[i+1 : j]), hole, true
	case strings.ContainsRune("@*#?!$-", c):
		return i + 2, "", hole, true
	}
	return 0, "", 0, false
}

func rmWords(command string) ([]string, bool) {
	var words, rm []string
	var plain []int
	var cur strings.Builder
	open, expanded, unquoted := false, false, 0
	env := map[string]string{}
	flush := func() {
		if open {
			words, plain = append(words, cur.String()), append(plain, unquoted)
			cur.Reset()
			open, unquoted = false, 0
		}
	}
	end := func() bool {
		flush()
		st, lead, exp := words, plain, expanded
		words, plain, expanded = nil, nil, false
		if rm != nil || len(st) == 0 {
			return false
		}
		if st[0] == "rm" {
			rm = st
			return true
		}
		if len(st) == 2 && st[0] == "export" {
			st, lead = st[1:], lead[1:]
		}
		if len(st) != 1 || exp {
			return false
		}
		name, value, found := strings.Cut(st[0], "=")
		if !found || !isName(name) || lead[0] < len(name)+1 || !strings.HasPrefix(value, "/") ||
			strings.Trim(value, "/") == "" || strings.ContainsAny(value, " \t*?[]~") {
			return false
		}
		env[name] = value
		return true
	}
	r := []rune(command)
	expand := func(i int) (int, bool) {
		next, name, kind, ok := expansion(r, i)
		if !ok {
			return 0, false
		}
		if value, known := env[name]; known && kind == hole {
			cur.WriteString(value)
		} else {
			cur.WriteRune(kind)
		}
		open, expanded = true, true
		return next, true
	}
	literal := true
	for i := 0; i < len(r); {
		c := r[i]
		if !open {
			literal = true
		}
		switch {
		case c == ' ' || c == '\t':
			flush()
			i++
		case c == ';' || c == '\n' || c == '&' && i+1 < len(r) && r[i+1] == '&':
			if !end() {
				return nil, false
			}
			if i++; c == '&' {
				i++
			}
		case c == '\'':
			stop := i + 1
			for stop < len(r) && r[stop] != '\'' {
				stop++
			}
			if stop >= len(r) {
				return nil, false
			}
			cur.WriteString(string(r[i+1 : stop]))
			open, literal = true, false
			i = stop + 1
		case c == '"':
			open, literal = true, false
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
					next, ok := expand(i)
					if !ok {
						return nil, false
					}
					i = next
				default:
					cur.WriteRune(r[i])
					i++
				}
			}
		case c == '$':
			next, ok := expand(i)
			if !ok {
				return nil, false
			}
			literal = false
			i = next
		case c == '`':
			stop := i + 1
			for stop < len(r) && r[stop] != '`' {
				stop++
			}
			if stop >= len(r) {
				return nil, false
			}
			cur.WriteRune(hole)
			open, expanded, literal = true, true, false
			i = stop + 1
		case strings.ContainsRune("|&<>(){}\\!#", c):
			return nil, false
		default:
			cur.WriteRune(c)
			open = true
			if literal {
				unquoted++
			}
			i++
		}
	}
	if !end() || rm == nil {
		return nil, false
	}
	return rm, true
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
	return part != "" && part != "." && part != ".." && !strings.ContainsAny(part, "*?[]~") &&
		(!strings.ContainsRune(part, hole) || strings.ContainsRune(part, solid))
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
	case first == "~" || strings.Trim(first, string(hole)) == "":
		need = 2
		parts = parts[1:]
	case strings.HasPrefix(first, "~") || !literal(first) && first != ".":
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
