package setup

import (
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/winenv"
)

func setLocalPanePath(env map[string]string, _, _ *string) {
	winenv.RefreshPath()
	env["PATH"] = os.Getenv("PATH")
}
