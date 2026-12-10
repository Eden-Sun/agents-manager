package runtime

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
)

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	t.Parallel()
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Of[APIBots]("APIBots"),
		redactguard.Exempt[BeginStopFunc]("BeginStopFunc", "function type"),
		redactguard.Of[Config]("Config"),
		redactguard.Of[CompletionOwner]("CompletionOwner"),
		redactguard.Exempt[CompletionStore]("CompletionStore", "interface with no state"),
		redactguard.Of[DBCompletionStore]("DBCompletionStore"),
		redactguard.Of[OwnerEnv]("OwnerEnv"),
		redactguard.Of[SessionCommit]("SessionCommit"),
		redactguard.Of[Settled]("Settled"),
		redactguard.Of[Recovery]("Recovery"),
		redactguard.Of[Attachment]("Attachment"),
		redactguard.Of[TurnPlan]("TurnPlan"),
		redactguard.Exempt[SpawnPorts]("SpawnPorts", "interface with no state"),
		redactguard.Exempt[HistoricalApplied]("HistoricalApplied", "enum"),
		redactguard.Of[RecoveryCounts]("RecoveryCounts"),
		redactguard.Of[ResumeProofError]("ResumeProofError"),
		redactguard.Exempt[ResumeProofKind]("ResumeProofKind", "closed enum of package constants; no code builds it from input"),
		redactguard.Exempt[RecoveryError]("RecoveryError", "fixed code string"),
		redactguard.Exempt[StartupCheckpoint]("StartupCheckpoint", "enum"),
		redactguard.Exempt[StartupRestore]("StartupRestore", "enum"),
		redactguard.Of[RecoveryHooks]("RecoveryHooks"),
		redactguard.Of[RecoveryPage]("RecoveryPage"),
		redactguard.Of[RecoverySteps]("RecoverySteps"),
		redactguard.Of[SettleHooks]("SettleHooks"),
		redactguard.Exempt[Completion]("Completion", "closed enum of package constants; no code builds it from input"),
		redactguard.Of[ConfigKeySource]("ConfigKeySource"),
		redactguard.Of[Events]("Events"),
		redactguard.Of[ExplicitRetireGuard]("ExplicitRetireGuard"),
		redactguard.Of[Finalized]("Finalized"),
		redactguard.Of[FullKey]("FullKey"),
		redactguard.Of[Guard]("Guard"),
		redactguard.Of[Installed]("Installed"),
		redactguard.Exempt[JoinError]("JoinError", "closed enum of package constants; no code builds it from input"),
		redactguard.Of[JoinState]("JoinState"),
		redactguard.Exempt[MessageEmitter]("MessageEmitter", "interface with no state"),
		redactguard.Of[PriorRef]("PriorRef"),
		redactguard.Of[RetireCandidate]("RetireCandidate"),
		redactguard.Exempt[RetireError]("RetireError", "closed enum of package constants; no code builds it from input"),
		redactguard.Of[RunKey]("RunKey"),
		redactguard.Of[RunSpec]("RunSpec"),
		redactguard.Of[RunnerOutcome]("RunnerOutcome"),
		redactguard.Exempt[Runtime]("Runtime", "holds mutexes so it is only used through *Runtime, whose String, GoString and LogValue print counts only"),
		redactguard.Of[SessionCursor]("SessionCursor"),
		redactguard.Exempt[StartupError]("StartupError", "closed enum of package constants; no code builds it from input"),
		redactguard.Exempt[StartupGate]("StartupGate", "holds only an atomic state; used through *StartupGate"),
		redactguard.Of[StartupGuard]("StartupGuard"),
		redactguard.Exempt[StartupSteps]("StartupSteps", "interface with no state"),
		redactguard.Of[StopEvidence]("StopEvidence"),
		redactguard.Of[StopProof]("StopProof"),
		redactguard.Of[SweeperEnv]("SweeperEnv"),
		redactguard.Of[TakenNotes]("TakenNotes"),
	})
}
