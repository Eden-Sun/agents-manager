package tools

import (
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func cliBaseName(arg string) string {
	arg = strings.TrimRight(strings.TrimSpace(arg), `/\`)
	if i := strings.LastIndexAny(arg, `/\`); i >= 0 {
		arg = arg[i+1:]
	}
	arg = strings.ToLower(arg)
	for _, ext := range []string{".exe", ".cmd", ".js", ".ps1"} {
		if trimmed, ok := strings.CutSuffix(arg, ext); ok {
			return trimmed
		}
	}
	return arg
}

func cmdFirstToken(s string) string {
	s = strings.TrimSpace(s)
	for len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		inner := s[1 : len(s)-1]
		if !strings.Contains(inner, `"`) {
			return inner
		}
		if inner[0] == '"' {
			s = inner
			continue
		}
		break
	}
	if len(s) > 0 && (s[0] == '"' || s[0] == '\'') {
		q := s[0]
		if end := strings.IndexByte(s[1:], q); end >= 0 {
			return s[1 : 1+end]
		}
		return s[1:]
	}
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		return s[:i]
	}
	return s
}

func ProcessMatchesCLI(p ports.HerdrProcessInfo, cli string) bool {
	target := cliBaseName(cli)
	if target == "" {
		return false
	}
	named := func(arg string) bool { return cliBaseName(arg) == target }
	if slices.ContainsFunc(p.Argv, named) || (p.Argv0 != nil && named(*p.Argv0)) {
		return true
	}
	if len(p.Argv) >= 3 && cliBaseName(p.Argv[0]) == "cmd" {
		for i := 1; i+1 < len(p.Argv); i++ {
			flag := strings.ToLower(strings.Trim(p.Argv[i], `"`))
			if flag == "/c" || flag == "/k" {
				return named(cmdFirstToken(p.Argv[i+1]))
			}
		}
	}
	return false
}
