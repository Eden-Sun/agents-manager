package hookproc

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

type BlockedReason struct {
	Code string
	Text string
}

func (p *Processor) BlockedReasonOf(run ports.RunID) (BlockedReason, bool) {
	if label := p.Paused.AgyLabel(run); label != nil {
		return BlockedReason{Code: "agy_dialog", Text: *label}, true
	}
	if p.AgyBusy.ToolConfirmationPending(run) {
		return BlockedReason{Code: "agy_dialog", Text: agyPermissionLabel}, true
	}
	return BlockedReason{}, false
}
