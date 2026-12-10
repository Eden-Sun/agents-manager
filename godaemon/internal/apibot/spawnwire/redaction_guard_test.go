package spawnwire

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
)

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	t.Parallel()
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Of[Deps]("Deps"),
		redactguard.Of[Hooks]("Hooks"),
		redactguard.Exempt[Ports]("Ports", "holds a mutex so it is only used through *Ports, whose String, GoString and LogValue print nothing but its type"),
		redactguard.Of[PromptAPI]("PromptAPI"),
	})
}
