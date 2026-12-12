package runwire

import (
	"context"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func QuotaSnapshots(ctx context.Context, store *qm.Store, hosts []string) (map[ports.QuotaKey]ports.QuotaSnapshot, map[ports.QuotaKey]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if store == nil {
		return nil, nil, quotaUnwired("the quota store")
	}
	readings, flagged := store.Readings()
	now := time.Now().UTC()
	out := make(map[ports.QuotaKey]ports.QuotaSnapshot, len(readings))
	stale := map[ports.QuotaKey]bool{}
	for key, q := range readings {
		if strings.Contains(key, "/") {
			if host, _ := qm.HostOfKey(key, hosts); host == qm.LocalHost {
				continue
			}
		}
		out[key] = snapshotOf(q)
		if qm.ReadingIsStale(&q, flagged[key], now) {
			stale[key] = true
		}
	}
	return out, stale, nil
}

type QuotaSnapshotSource struct {
	Store func() *qm.Store
	Hosts func() []string
}

func (s QuotaSnapshotSource) QuotaSnapshot(ctx context.Context) (map[ports.QuotaKey]ports.QuotaSnapshot, error) {
	if s.Store == nil {
		return nil, quotaUnwired("the quota store")
	}
	if s.Hosts == nil {
		return nil, quotaUnwired("the host list")
	}
	out, _, err := QuotaSnapshots(ctx, s.Store(), s.Hosts())
	return out, err
}
