package hookproc

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

type BlockedReason struct {
	Code string
	Text string
}

func (p *Processor) BlockedReasonOf(run ports.RunID) (BlockedReason, bool) {
	return BlockedReason{}, false
}
