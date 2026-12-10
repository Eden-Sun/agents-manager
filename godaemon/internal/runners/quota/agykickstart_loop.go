package quota

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const AgyKickstartLoopName = "agy-kickstart"

type PollableHostList interface {
	PollableHosts(ctx context.Context) []string
}

type AgyKickstartLoop struct {
	Kick  *AgyKickstart
	Hosts PollableHostList
	Clock ports.Clock
}

func NewAgyKickstartLoop(kick *AgyKickstart, hosts PollableHostList, clock ports.Clock) *AgyKickstartLoop {
	return &AgyKickstartLoop{Kick: kick, Hosts: hosts, Clock: clock}
}

func (l *AgyKickstartLoop) Run(ctx context.Context) {
	runPeriodic(ctx, l.Clock, KickTick, KickTick, func(ctx context.Context) {
		l.Kick.Tick(ctx, l.Hosts.PollableHosts(ctx))
	})
}
