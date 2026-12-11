package tools

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
)

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Of[Call]("Call"),
		redactguard.Of[Limits]("Limits"),
		redactguard.Of[Local]("Local"),
		redactguard.Of[LocalConfig]("LocalConfig"),
		redactguard.Of[Remote]("Remote"),
		redactguard.Of[RemoteConfig]("RemoteConfig"),
	})
}
