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
		redactguard.Exempt[BackgroundJobs]("BackgroundJobs", iface),
		redactguard.Exempt[Bulk]("Bulk", runner),
		redactguard.Exempt[BulkDeps]("BulkDeps", deps),
		redactguard.Exempt[Cand]("Cand", display),
		redactguard.Exempt[DueOutcome]("DueOutcome", "reason is a fixed skip code"),
		redactguard.Exempt[Events]("Events", iface),
		redactguard.Exempt[HostFences]("HostFences", iface),
		redactguard.Exempt[Lifecycle]("Lifecycle", iface),
		redactguard.Exempt[Scope]("Scope", display),
		redactguard.Exempt[Skip]("Skip", "closed enum with a count; no input text"),
		redactguard.Exempt[Skipped]("Skipped", display),
		redactguard.Exempt[SupervisorLock]("SupervisorLock", iface),
		redactguard.Exempt[Target]("Target", display),
	})
}
