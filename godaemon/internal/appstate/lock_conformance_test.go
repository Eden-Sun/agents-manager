package appstate

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestBotLocksConformance(t *testing.T) {
	portstest.RunBotLockConformance(t, func() ports.BotLock { return NewBotLocks() })
}
