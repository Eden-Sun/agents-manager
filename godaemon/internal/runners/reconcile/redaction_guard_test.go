package reconcile

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
)

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	const display = "bot ids, names, kinds, hosts and states that the API already returns; no credentials or payloads"
	const deps = "dependency bundle passed once at construction; never logged"
	const iface = "interface; implementations own their own redaction"
	const runner = "holds mutexes and dependencies; only used through pointers and never logged"
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Exempt[AdoptIn]("AdoptIn", display),
		redactguard.Exempt[PaneDeps]("PaneDeps", deps),
		redactguard.Exempt[PaneHerdr]("PaneHerdr", iface),
		redactguard.Exempt[PaneHosts]("PaneHosts", iface),
		redactguard.Exempt[PaneProbe]("PaneProbe", iface),
		redactguard.Exempt[PaneSideEffects]("PaneSideEffects", iface),
		redactguard.Exempt[Panes]("Panes", runner),
		redactguard.Exempt[AutostartStatus]("AutostartStatus", "closed enum of package constants"),
		redactguard.Exempt[BackgroundJobs]("BackgroundJobs", iface),
		redactguard.Exempt[BootRecovery]("BootRecovery", iface),
		redactguard.Exempt[BotStarter]("BotStarter", iface),
		redactguard.Exempt[Bulk]("Bulk", runner),
		redactguard.Exempt[BulkDeps]("BulkDeps", deps),
		redactguard.Exempt[Cand]("Cand", display),
		redactguard.Exempt[DueOutcome]("DueOutcome", "reason is a fixed skip code"),
		redactguard.Exempt[Events]("Events", iface),
		redactguard.Exempt[HostFences]("HostFences", iface),
		redactguard.Exempt[HostNames]("HostNames", iface),
		redactguard.Exempt[HostReconciler]("HostReconciler", iface),
		redactguard.Exempt[HostState]("HostState", iface),
		redactguard.Of[Intent]("Intent"),
		redactguard.Exempt[IntentDeps]("IntentDeps", deps),
		redactguard.Exempt[IntentRecovery]("IntentRecovery", runner),
		redactguard.Exempt[IntentStore]("IntentStore", iface),
		redactguard.Exempt[Lifecycle]("Lifecycle", iface),
		redactguard.Exempt[Lost]("Lost", display),
		redactguard.Of[Outcome]("Outcome"),
		redactguard.Exempt[RestartHold]("RestartHold", iface),
		redactguard.Exempt[RestartLifecycle]("RestartLifecycle", iface),
		redactguard.Exempt[Reviver]("Reviver", iface),
		redactguard.Exempt[Runner]("Runner", runner),
		redactguard.Exempt[RunnerDeps]("RunnerDeps", deps),
		redactguard.Exempt[Scope]("Scope", display),
		redactguard.Exempt[Skip]("Skip", "closed enum with a count; no input text"),
		redactguard.Exempt[Skipped]("Skipped", display),
		redactguard.Exempt[StartupRecovery]("StartupRecovery", iface),
		redactguard.Exempt[SupervisorLock]("SupervisorLock", iface),
		redactguard.Exempt[Target]("Target", display),
		redactguard.Exempt[TurnCommands]("TurnCommands", iface),
		redactguard.Exempt[PassHerdr]("PassHerdr", iface),
		redactguard.Exempt[PassHosts]("PassHosts", iface),
		redactguard.Exempt[AgentCover]("AgentCover", iface),
		redactguard.Exempt[SharedOwned]("SharedOwned", iface),
		redactguard.Exempt[SpawnHintStore]("SpawnHintStore", iface),
		redactguard.Exempt[PassRuns]("PassRuns", iface),
		redactguard.Exempt[ChildRetirement]("ChildRetirement", iface),
		redactguard.Exempt[PaneWatch]("PaneWatch", iface),
		redactguard.Exempt[PaneSurvey]("PaneSurvey", iface),
		redactguard.Exempt[ChildModels]("ChildModels", iface),
		redactguard.Exempt[Deferrer]("Deferrer", iface),
		redactguard.Exempt[BotStatus]("BotStatus", iface),
		redactguard.Exempt[RecoveryDeps]("RecoveryDeps", deps),
		redactguard.Exempt[HostPassDeps]("HostPassDeps", deps),
		redactguard.Exempt[Recovery]("Recovery", runner),
		redactguard.Exempt[HostPass]("HostPass", runner),
		redactguard.Exempt[AutostartReviver]("AutostartReviver", runner),
		redactguard.Exempt[ReviveDeps]("ReviveDeps", deps),
		redactguard.Exempt[BootPass]("BootPass", iface),
		redactguard.Exempt[ReviveHosts]("ReviveHosts", iface),
		redactguard.Exempt[ReviveMaintenance]("ReviveMaintenance", iface),
		redactguard.Exempt[LockedStarter]("LockedStarter", iface),
	})
}
