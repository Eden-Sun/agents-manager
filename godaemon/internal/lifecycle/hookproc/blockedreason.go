package hookproc

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

type BlockedReason struct {
	Code string
	Text string
}

func (p *Processor) BlockedReasonOf(run ports.RunID) (BlockedReason, bool) {
	label := p.Paused.AgyLabel(run)
	if label == nil {
		return BlockedReason{}, false
	}
	return BlockedReason{Code: "agy_dialog", Text: *label}, true
}
