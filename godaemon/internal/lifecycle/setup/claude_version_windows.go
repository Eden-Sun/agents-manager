package setup

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/winenv"
)

func init() {
	windowsClaudeVersion = func(ctx context.Context) string {
		return winenv.VersionOf(ctx, winenv.Find("claude"))
	}
}
