package anthropic

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
)

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Of[Client]("Client"),
		redactguard.Exempt[Codec]("Codec", "empty struct; holds no data"),
		redactguard.Exempt[Envelope]("Envelope", "interface with no state"),
		redactguard.Exempt[Extras]("Extras", "booleans and counters only"),
		redactguard.Of[MessagesRequest]("MessagesRequest"),
		redactguard.Of[ModelsClient]("ModelsClient"),
		redactguard.Of[OneShotRequest]("OneShotRequest"),
		redactguard.Exempt[ProgressFunc]("ProgressFunc", "function type"),
		redactguard.Of[Provider]("Provider"),
		redactguard.Of[StreamAssembler]("StreamAssembler"),
		redactguard.Of[StreamError]("StreamError"),
	})
}
