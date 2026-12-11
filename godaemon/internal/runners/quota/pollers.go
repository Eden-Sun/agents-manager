package quota

import (
	"context"
	"time"

	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const (
	ClaudePoll = 60 * time.Second
	GrokPoll   = 30 * time.Second
	AgyPoll    = 60 * time.Second
)

type PollHosts func(ctx context.Context) []string

func sleepOrDone(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func RunCodexPoller(ctx context.Context, hosts PollHosts, refresh func(ctx context.Context, host string) (bool, error), fromPanes func(ctx context.Context, host string) int, now func() time.Time) {
	var lastServer *time.Time
	for {
		askServer := lastServer == nil || now().Sub(*lastServer) >= qm.CodexPoll
		if askServer {
			t := now()
			lastServer = &t
		}
		qm.ForEachHost(hosts(ctx), func(host string) {
			if askServer {
				_, _ = refresh(ctx, host)
			}
			fromPanes(ctx, host)
		})
		if !sleepOrDone(ctx, qm.CodexPanePoll) {
			return
		}
	}
}

func RunClaudePoller(ctx context.Context, hosts PollHosts, sweepStale func(ctx context.Context), syncNoFiveHour func(ctx context.Context), refresh func(ctx context.Context, host string) (bool, error), expiryIfDue func(ctx context.Context, host string)) {
	sweepStale(ctx)
	for {
		syncNoFiveHour(ctx)
		qm.ForEachHost(hosts(ctx), func(host string) {
			_, _ = refresh(ctx, host)
			expiryIfDue(ctx, host)
		})
		if !sleepOrDone(ctx, ClaudePoll) {
			return
		}
	}
}

func RunGrokPoller(ctx context.Context, hosts PollHosts, sweepStale func(ctx context.Context), ifDue func(ctx context.Context, host string) (*bool, error)) {
	sweepStale(ctx)
	for {
		qm.ForEachHost(hosts(ctx), func(host string) {
			_, _ = ifDue(ctx, host)
		})
		if !sleepOrDone(ctx, GrokPoll) {
			return
		}
	}
}

func RunAgyPoller(ctx context.Context, hosts PollHosts, ifDue func(ctx context.Context, host string) (*bool, error), identities func(ctx context.Context, host string)) {
	for {
		qm.ForEachHost(hosts(ctx), func(host string) {
			_, _ = ifDue(ctx, host)
			identities(ctx, host)
		})
		if !sleepOrDone(ctx, AgyPoll) {
			return
		}
	}
}

func RunAgyIdentityPoller(ctx context.Context, hosts PollHosts, recheckNames func(ctx context.Context, host string) []string, recheck func(ctx context.Context, host, name string)) {
	for {
		if !sleepOrDone(ctx, AgyIdentityRecheck) {
			return
		}
		for _, host := range hosts(ctx) {
			for _, name := range recheckNames(ctx, host) {
				recheck(ctx, host, name)
			}
		}
	}
}
