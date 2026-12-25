package start

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

func isVoiceLaunch(kind string, env map[string]any) bool {
	return kinds.Harness(kind) == "claude" && voicecall.UsesCallAudio(stringEnv(env))
}

func manualPermissionArgs(args []string) []string {
	out := []string{"--permission-mode", "manual"}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--dangerously-skip-permissions", a == "--allow-dangerously-skip-permissions", strings.HasPrefix(a, "--permission-mode="):
		case a == "--permission-mode":
			i++
		default:
			out = append(out, a)
		}
	}
	return out
}
