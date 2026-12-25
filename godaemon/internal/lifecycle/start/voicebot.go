package start

import "strings"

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
