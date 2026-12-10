package runner

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
)

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	t.Parallel()
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Exempt[Adapter]("Adapter", "holds mutexes so it is only used through *Adapter, whose String, GoString and LogValue print the provider label only"),
		redactguard.Of[Committed]("Committed"),
		redactguard.Exempt[ErrorKind]("ErrorKind", "closed enum of package constants; no code builds it from input"),
		redactguard.Exempt[FixedKey]("FixedKey", "implements KeySource and prints redacted"),
		redactguard.Of[Halt]("Halt"),
		redactguard.Exempt[HaltKind]("HaltKind", "closed enum of package constants; no code builds it from input"),
		redactguard.Of[HTTPConfig]("HTTPConfig"),
		redactguard.Of[Limits]("Limits"),
		redactguard.Of[Outcome]("Outcome"),
		redactguard.Of[Probe]("Probe"),
		redactguard.Of[ProviderInitError]("ProviderInitError"),
		redactguard.Exempt[ProbeKind]("ProbeKind", "closed enum of package constants; no code builds it from input"),
		redactguard.Of[RunError]("RunError"),
		redactguard.Of[SaveDiag]("SaveDiag"),
		redactguard.Of[Secret]("Secret"),
		redactguard.Exempt[StoreError]("StoreError", "closed enum of two package constants; no code builds it from input"),
		redactguard.Of[StuckBotEntry]("StuckBotEntry"),
		redactguard.Of[StuckInfo]("StuckInfo"),
		redactguard.Of[SweepReport]("SweepReport"),
		redactguard.Of[Sweeper]("Sweeper"),
		redactguard.Of[TurnKey]("TurnKey"),
		redactguard.Exempt[JournalFailure]("JournalFailure", "closed enum of package constants; no code builds it from input"),
		redactguard.Exempt[Events]("Events", "interface with no state"),
		redactguard.Exempt[Journal]("Journal", "interface with no state"),
		redactguard.Exempt[KeySource]("KeySource", "interface; implementations redact"),
		redactguard.Exempt[Model]("Model", "interface with no state"),
		redactguard.Exempt[ProgressSink]("ProgressSink", "function type"),
		redactguard.Exempt[SweeperEnv]("SweeperEnv", "interface with no state"),
		redactguard.Exempt[Tools]("Tools", "interface with no state"),
		redactguard.Exempt[AdapterIdentity]("AdapterIdentity", "alias of core.AdapterIdentity, guarded in core"),
	})
}
