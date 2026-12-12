package updatechain

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
)

func TestUC6BusyIncludesMuseJobsUnreadable(t *testing.T) {
	unreadable := reconcile.Cand{
		BotID: "bot-muse", Kind: "muse", State: "running", AgentStatus: "idle",
		HasUpdate: true, JobsUnreadable: true,
	}
	if !busy(unreadable) {
		t.Fatal("muse bot whose background jobs could not be read is not busy; want it scheduled for a later retry")
	}
	otherKind := unreadable
	otherKind.BotID = "bot-claude"
	otherKind.Kind = "claude"
	if busy(otherKind) {
		t.Fatal("claude cand with JobsUnreadable set is busy; the unreadable skip must stay muse-only")
	}
	readable := unreadable
	readable.JobsUnreadable = false
	if busy(readable) {
		t.Fatal("muse cand with readable jobs (no background jobs recorded) is busy, want not busy")
	}
}
