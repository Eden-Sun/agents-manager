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

func ProcessMatchesCLI(p ports.HerdrProcessInfo, cli string) bool {
	target := cliBaseName(cli)
	if target == "" {
		return false
	}
	named := func(arg string) bool { return cliBaseName(arg) == target }
	return slices.ContainsFunc(p.Argv, named) || (p.Argv0 != nil && named(*p.Argv0))
}
