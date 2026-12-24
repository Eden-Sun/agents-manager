package rmconfirm

import (
	"regexp"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

const (
	hole  = '\x00'
	solid = '\x01'
)

var (
	shortFlags   = regexp.MustCompile(`^-[rRfvdiI]+$`)
	longFlags    = map[string]bool{"--recursive": true, "--force": true, "--verbose": true, "--dir": true}
	specialNames = map[string]bool{
		"IFS": true, "PATH": true, "HOME": true, "PWD": true, "OLDPWD": true, "RANDOM": true, "SECONDS": true,
		"LINENO": true, "UID": true, "EUID": true, "PPID": true, "SHELL": true, "USER": true, "LOGNAME": true,
		"TMPDIR": true, "ENV": true, "CDPATH": true, "LANG": true,
	}
)

func Approvable(rm tuiprompts.DangerousRm) bool {
	return rm.YesNoOnYes && !rm.CommandTruncated && rm.CommandRows == 1 && Refusal(rm.Command) == ""
}

func Refusal(command string) string {
	command = strings.TrimSpace(command)
	if command == "" {
		return "no command on screen"
	}
	if strings.ContainsAny(command, "\r…"+string(hole)+string(solid)) || strings.HasSuffix(command, "...") {
		return "command is not shown whole"
	}
	words, ok := rmWords(command)
	if !ok {
		return "command is not one plain rm after literal assignments"
	}
	var targets []word
	recursive, flags := false, true
	for _, w := range words[1:] {
		switch {
		case flags && w.text == "--":
			flags = false
		case flags && strings.HasPrefix(w.text, "-"):
			if !shortFlags.MatchString(w.text) && !longFlags[w.text] {
				return "option is not a plain rm flag"
			}
			recursive = recursive || w.text == "--recursive" || !strings.HasPrefix(w.text, "--") && strings.ContainsAny(w.text, "rR")
		default:
			targets = append(targets, w)
		}
	}
	if len(targets) == 0 {
		return "no target"
	}
	for _, w := range targets {
		if strings.Contains(w.raw, "..") || !safeTarget(w.text, recursive) {
			return "target could reach / or the home directory: " + w.raw
		}
	}
	return ""
}

func isName(s string) bool {
	for i, c := range s {
		if c != '_' && !isAlnum(c) || i == 0 && (c == '_' || '0' <= c && c <= '9') {
			return false
		}
	}
	return s != ""
}

func plainName(s string) bool {
	return isName(s) && !specialNames[s] && !strings.HasPrefix(s, "BASH") && !strings.HasPrefix(s, "LC_")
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
					if plainName(v) {
						return j + 1, "", solid, true
					}
					return j + 1, "", hole, true
				}
				return 0, "", 0, false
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
		name = string(r[i+1 : j])
		if name == "_" || '0' <= c && c <= '9' {
			return 0, "", 0, false
		}
		return j, name, hole, true
	}
	return 0, "", 0, false
}

type word struct {
	text, raw string
	unquoted  int
}

func rmWords(command string) ([]word, bool) {
	var words, rm []word
	var cur strings.Builder
	open, expanded, literal, unquoted, start := false, false, true, 0, 0
	env := map[string]string{}
	r := []rune(command)
	flush := func(at int) {
		if open {
			words = append(words, word{text: cur.String(), raw: string(r[start:at]), unquoted: unquoted})
			cur.Reset()
			open, unquoted = false, 0
		}
	}
	end := func(at int) bool {
		flush(at)
		st, exp := words, expanded
		words, expanded = nil, false
		if rm != nil || len(st) == 0 {
			return false
		}
		if st[0].text == "rm" {
			rm = st
			return true
		}
		if len(st) == 2 && st[0].text == "export" {
			st = st[1:]
		}
		if len(st) != 1 || exp {
			return false
		}
		name, value, found := strings.Cut(st[0].text, "=")
		if !found || !plainName(name) || st[0].unquoted < len(name)+1 || !strings.HasPrefix(value, "/") ||
			strings.Trim(value, "/") == "" || strings.ContainsAny(value, " \t*?[]~") || strings.Contains(value, "..") {
			return false
		}
		env[name] = value
		return true
	}
	begin := func(at int) {
		if !open {
			open, literal, start = true, true, at
		}
	}
	expand := func(i int, quoted bool) (int, bool) {
		next, name, kind, ok := expansion(r, i)
		if !ok {
			return 0, false
		}
		if value, known := env[name]; known && kind == hole {
			cur.WriteString(value)
		} else if kind == solid && !quoted {
			cur.WriteRune(hole)
		} else {
			cur.WriteRune(kind)
		}
		expanded = true
		return next, true
	}
	for i := 0; i < len(r); {
		c := r[i]
		switch {
		case c == ' ' || c == '\t':
			flush(i)
			i++
		case c == ';' || c == '\n' || c == '&' && i+1 < len(r) && r[i+1] == '&':
			if !end(i) {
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
			begin(i)
			cur.WriteString(string(r[i+1 : stop]))
			literal = false
			i = stop + 1
		case c == '"':
			begin(i)
			literal = false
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
					next, ok := expand(i, true)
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
			begin(i)
			next, ok := expand(i, false)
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
			begin(i)
			cur.WriteRune(hole)
			expanded, literal = true, false
			i = stop + 1
		case strings.ContainsRune("|&<>(){}\\!#", c):
			return nil, false
		default:
			begin(i)
			cur.WriteRune(c)
			if literal {
				unquoted++
			}
			i++
		}
	}
	if !end(len(r)) || rm == nil {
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

func expands(part string) bool {
	return strings.ContainsAny(part, string(hole)+string(solid))
}

func literal(part string) bool {
	return part != "" && part != "." && !strings.ContainsAny(part, "*?[]~") && !expands(part)
}

func safeTarget(text string, recursive bool) bool {
	parts := strings.Split(text, "/")
	first, rest := parts[0], parts[1:]
	switch {
	case first == string(solid):
		if strings.Join(rest, "") == "" {
			return false
		}
		return !recursive || literal(rest[0])
	case first == "" || first == "~":
		n := 0
		for n < len(rest) && literal(rest[n]) {
			n++
		}
		home := first == "~"
		switch {
		case home:
		case n >= 2 && (rest[0] == "home" || rest[0] == "Users"):
			home, n = true, n-2
		case n >= 1 && rest[0] == "root":
			home, n = true, n-1
		}
		switch {
		case !recursive, !home && n >= 1 && rest[0] == "tmp":
			return n >= 2
		}
		return n >= 3
	}
	return !expands(text) && (literal(first) || first == "." && len(rest) > 0 && literal(rest[0]))
}
