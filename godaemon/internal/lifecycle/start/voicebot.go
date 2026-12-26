package start

import (
	"slices"
	"strings"
)

const (
	bypassFlag      = "--dangerously-skip-permissions"
	allowBypassFlag = "--allow-dangerously-skip-permissions"
)

func permissionModeArgs(args []string, mode string) []string {
	out := []string{"--permission-mode", mode}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == bypassFlag, a == allowBypassFlag, strings.HasPrefix(a, "--permission-mode="):
		case a == "--permission-mode":
			i++
		default:
			out = append(out, a)
		}
	}
	return out
}

func ownModeArgs(args []string, mode string) []string {
	bypass := slices.Contains(args, bypassFlag)
	if mode == "" || (bypass && mode == "bypassPermissions") {
		return args
	}
	out := permissionModeArgs(args, mode)
	if bypass || slices.Contains(args, allowBypassFlag) {
		out = append([]string{allowBypassFlag}, out...)
	}
	return out
}
