package start

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	bypassFlag      = "--dangerously-skip-permissions"
	allowBypassFlag = "--allow-dangerously-skip-permissions"
)

func permissionModeArgs(args []string, mode string) []string {
	return append([]string{"--permission-mode", mode}, withoutModeArgs(args)...)
}

func withoutModeArgs(args []string) []string {
	out := []string{}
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

func phoneBot(bot db.Bot) (db.Bot, error) {
	bot.AutoApprove = 0
	args, err := json.Marshal(withoutModeArgs(botArgs(bot)))
	bot.ArgsJSON = string(args)
	return bot, err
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
