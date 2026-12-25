package rmconfirm

import (
	"regexp"
	"sort"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

const (
	litRe  = `(?:\.?[A-Za-z0-9_][A-Za-z0-9_.+-]*)`
	nameRe = `[A-Za-z][A-Za-z0-9_]*`
	edgeRe = `[A-Za-z0-9_-]*`
)

var (
	alphabet   = regexp.MustCompile(`^[A-Za-z0-9 _./*?$"{}:=;&~+-]*$`)
	shortFlags = regexp.MustCompile(`^-[rRfvdiI]+$`)
	longFlags  = map[string]bool{"--recursive": true, "--force": true, "--verbose": true, "--dir": true}
	literalRe  = regexp.MustCompile(`^` + litRe + `$`)
	globRe     = regexp.MustCompile(`^[A-Za-z0-9_.*?+-]+$`)
	assignRe   = regexp.MustCompile(`^(?:export +)?(` + nameRe + `)=("?)((?:/` + litRe + `)+)("?)$`)
	bareRe     = regexp.MustCompile(`^(` + edgeRe + `)(?:\$(` + nameRe + `)|\$\{(` + nameRe + `)\}|"\$(` + nameRe + `)"|"\$\{(` + nameRe + `)\}")(` + edgeRe + `)$`)
	bareProven = regexp.MustCompile(`^(` + edgeRe + `)"\$\{(` + nameRe + `):\?[A-Za-z0-9_ -]*\}"(` + edgeRe + `)$`)
	wrapRe     = regexp.MustCompile(`^(` + edgeRe + `)(?:\$(` + nameRe + `)|\$\{(` + nameRe + `)\})(` + edgeRe + `)$`)
	wrapProven = regexp.MustCompile(`^(` + edgeRe + `)\$\{(` + nameRe + `):\?[A-Za-z0-9_ -]*\}(` + edgeRe + `)$`)
)

type kind int

const (
	literal kind = iota
	glob
	hole
	proven
)

type part struct {
	kind                 kind
	text, name, pre, suf string
}

type target struct {
	root  string
	parts []part
}

func Approvable(rm tuiprompts.DangerousRm) bool {
	return !rm.Unverified && !rm.Rmdir && rm.YesNoOnYes && !rm.CommandTruncated && rm.CommandRows == 1 && Refusal(rm.Command) == ""
}

func Refusal(command string) string {
	_, _, reason := decide(command)
	return reason
}

func decide(command string) (targets []target, recursive bool, reason string) {
	command = strings.TrimSpace(command)
	if command == "" {
		return nil, false, "no command on screen"
	}
	if !alphabet.MatchString(command) || strings.HasSuffix(command, "...") {
		return nil, false, "command has characters outside the accepted set or is cut short"
	}
	steps := strings.Split(strings.ReplaceAll(command, "&&", ";"), ";")
	env := map[string][]string{}
	for _, step := range steps[:len(steps)-1] {
		m := assignRe.FindStringSubmatch(strings.TrimSpace(step))
		if m == nil || m[2] != m[4] || strings.Contains(m[3], "..") || specialName(m[1]) {
			return nil, false, "only literal absolute-path assignments may come before the rm"
		}
		env[m[1]] = strings.Split(m[3][1:], "/")
	}
	words, ok := fields(steps[len(steps)-1])
	if !ok || len(words) == 0 || words[0] != "rm" {
		return nil, false, "command is not one plain rm"
	}
	var raw []string
	flags := true
	for _, w := range words[1:] {
		switch {
		case flags && w == "--":
			flags = false
		case flags && strings.HasPrefix(w, "-"):
			if !shortFlags.MatchString(w) && !longFlags[w] {
				return nil, false, "option is not a plain rm flag"
			}
			recursive = recursive || w == "--recursive" || !strings.HasPrefix(w, "--") && strings.ContainsAny(w, "rR")
		default:
			raw = append(raw, w)
		}
	}
	if len(raw) == 0 {
		return nil, false, "no target"
	}
	for _, w := range raw {
		t, ok := parseTarget(w, env)
		if !ok {
			return nil, false, "target is not in the accepted form: " + w
		}
		if unverifiedHome(t) {
			return nil, false, "target names a home directory outside the usual place: " + w
		}
		if !deepEnough(t, recursive) {
			return nil, false, "target could reach / or the home directory: " + w
		}
		targets = append(targets, t)
	}
	return targets, recursive, ""
}

func fields(s string) ([]string, bool) {
	var out []string
	start, quoted := -1, false
	for i, c := range s {
		switch {
		case c == '"':
			quoted = !quoted
		case c == ' ' && !quoted:
			if start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out, !quoted
}

func parseTarget(w string, env map[string][]string) (target, bool) {
	wrapped := len(w) >= 2 && strings.HasPrefix(w, `"`) && strings.HasSuffix(w, `"`) && !strings.Contains(w[1:len(w)-1], `"`)
	if wrapped {
		w = w[1 : len(w)-1]
	}
	var t target
	switch {
	case strings.HasPrefix(w, "~/") && !wrapped:
		t.root, w = "~/", w[2:]
	case strings.HasPrefix(w, "/"):
		t.root, w = "/", w[1:]
	}
	pieces := strings.Split(w, "/")
	for i, piece := range pieces {
		p, ok := parsePart(piece, wrapped)
		if !ok || p.kind == glob && i != len(pieces)-1 {
			return target{}, false
		}
		if value, assigned := env[p.name]; assigned && p.kind == hole {
			if i != 0 || t.root != "" || p.pre != "" {
				return target{}, false
			}
			t.root = "/"
			for j, v := range value {
				if j == len(value)-1 {
					v += p.suf
				}
				if !literalRe.MatchString(v) || strings.Contains(v, "..") {
					return target{}, false
				}
				t.parts = append(t.parts, part{kind: literal, text: v})
			}
			continue
		}
		if p.kind == hole && !wrapped && !strings.Contains(piece, `"`) {
			return target{}, false
		}
		t.parts = append(t.parts, p)
	}
	return t, true
}

func parsePart(s string, wrapped bool) (part, bool) {
	if strings.Contains(s, "..") {
		return part{}, false
	}
	if literalRe.MatchString(s) {
		return part{kind: literal, text: s}, true
	}
	if !wrapped && globRe.MatchString(s) && strings.ContainsAny(s, "*?") {
		return part{kind: glob, text: s}, true
	}
	plain, sure := bareRe, bareProven
	if wrapped {
		plain, sure = wrapRe, wrapProven
	}
	if m := sure.FindStringSubmatch(s); m != nil {
		return part{kind: proven, name: m[2], pre: m[1], suf: m[3]}, !specialName(m[2])
	}
	if m := plain.FindStringSubmatch(s); m != nil {
		name := strings.Join(m[2:len(m)-1], "")
		return part{kind: hole, name: name, pre: m[1], suf: m[len(m)-1]}, !specialName(name)
	}
	return part{}, false
}

func literalPrefix(parts []part) int {
	n := 0
	for n < len(parts) && parts[n].kind == literal {
		n++
	}
	return n
}

func needed(t target, recursive bool) (skip, need int) {
	n := literalPrefix(t.parts)
	first := ""
	if n > 0 {
		first = strings.ToLower(t.parts[0].text)
	}
	home := t.root == "~/"
	switch {
	case home:
	case n >= 2 && (first == "home" || first == "users"):
		home, skip = true, 2
	case n >= 1 && first == "root":
		home, skip = true, 1
	}
	if !recursive || !home && n >= 1 && t.parts[0].text == "tmp" {
		return skip, 2
	}
	return skip, 3
}

func unverifiedHome(t target) bool {
	if t.root != "/" {
		return false
	}
	for i, p := range t.parts {
		if i == 0 || p.kind != literal {
			continue
		}
		switch strings.ToLower(p.text) {
		case "home", "users", "root":
			return true
		}
	}
	return false
}

func deepEnough(t target, recursive bool) bool {
	if t.root != "" {
		skip, need := needed(t, recursive)
		return literalPrefix(t.parts)-skip >= need
	}
	if first := t.parts[0]; first.kind == proven && first.pre == "" && first.suf == "" {
		return len(t.parts) >= 2 && (!recursive || t.parts[1].kind == literal)
	}
	for _, p := range t.parts {
		if p.kind == hole || p.kind == proven {
			return false
		}
	}
	return t.parts[0].kind == literal
}

func specialName(name string) bool {
	name = strings.ToLower(name)
	for _, prefix := range specialPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	if len(name) >= 3 && strings.HasPrefix(name, "ps") && '0' <= name[2] && name[2] <= '9' {
		return true
	}
	i := sort.SearchStrings(specialNames, name)
	return i < len(specialNames) && specialNames[i] == name
}

var specialPrefixes = []string{"bash", "comp_", "epoch", "hist", "lc_", "prompt", "readline_", "zsh"}

var specialNames = []string{
	"aliases", "argc", "argv", "argv0", "baud", "builtins", "cdpath", "child_max", "columns", "commands",
	"compreply", "coproc", "correct_ignore", "correct_ignore_file", "cputype", "dirstack", "dirstacksize",
	"dis_aliases", "dis_builtins", "dis_functions", "dis_functions_source", "dis_galiases", "dis_patchars", "dis_reswords", "dis_saliases", "egid",
	"emacs", "env", "errno", "errnos", "euid", "execignore", "fcedit", "fignore", "fpath", "funcfiletrace",
	"funcname", "funcnest", "funcsourcetrace", "funcstack", "functions", "functions_source", "functrace", "galiases", "gid",
	"globignore", "groups", "home", "host", "hostfile", "hostname", "hosttype", "ifs", "ignoreeof", "inputrc",
	"inside_emacs", "jobdirs", "jobstates", "jobtexts", "keyboard_hack", "keymaps", "keytimeout", "lang",
	"langinfo", "language", "lineno", "lines", "listmax", "logcheck", "logname", "machtype", "mail", "mailcheck",
	"mailpath", "manpath", "mapfile", "match", "mbegin", "mend", "module_path", "modules", "nameddirs", "nullcmd",
	"oldpwd", "optarg", "opterr", "optind", "options", "ostype", "parameters", "patchars", "path", "pipestatus",
	"posixly_correct", "postedit", "ppid", "psvar", "pwd", "random", "readnullcmd", "reply", "reportmemory",
	"reporttime", "reswords", "rprompt", "rprompt2", "rps1", "rps2", "saliases", "savehist", "seconds", "shell",
	"shellopts", "shlvl", "signals", "sprompt", "srandom", "status", "stty", "sysparams", "term", "termcap",
	"terminfo", "terminfo_dirs", "timefmt", "timeformat", "tmout", "tmpdir", "tmpprefix", "tmpsuffix",
	"try_block_error", "try_block_interrupt", "tty", "ttyidle", "uid", "user", "userdirs", "usergroups",
	"username", "vendor", "watch", "watchfmt", "widgets", "wordchars", "zbeep", "zdotdir", "zle_bracketed_paste",
	"zle_highlight", "zle_line_aborted", "zle_remove_suffix_chars", "zle_rprompt_indent",
	"zle_space_suffix_chars", "zle_state",
}
