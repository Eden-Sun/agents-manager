package admin

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

const (
	ShareOutboxMaxBytes uint64 = 500 * 1024 * 1024
	ShareOutboxMaxFiles int    = 1000
)

type RemoteBudget struct{ Env SiteEnv }

var _ core.RemoteBudget = RemoteBudget{}

func connKey(c *FencedConn) string {
	return fmt.Sprintf("%s#%d", c.Fence.HostID, c.Fence.Generation)
}

func (b RemoteBudget) ConnKey(ctx context.Context, host string) (string, bool) {
	c, ok := b.Env.HostConn(ctx, host)
	if !ok || c == nil {
		return "", false
	}
	return connKey(c), true
}

func (b RemoteBudget) Connected(ctx context.Context, host string) bool {
	c, ok := b.Env.HostConn(ctx, host)
	return ok && c != nil && c.IsConnected()
}

func (b RemoteBudget) remote(ctx context.Context, botID string) (*RemoteSite, error) {
	site, err := Resolve(ctx, b.Env, botID)
	if err != nil {
		return nil, err
	}
	if site.Remote == nil {
		return nil, core.ErrUnavailable
	}
	return site.Remote, nil
}

func (b RemoteBudget) Measure(ctx context.Context, botID string) (core.Place, core.Measured, error) {
	r, err := b.remote(ctx, botID)
	if err != nil {
		return core.Place{}, core.Measured{}, err
	}
	at := core.Place{Workspace: r.Workspace, Host: r.Host, Conn: connKey(r.Conn)}
	m, err := r.Measure(ctx)
	if err != nil {
		return core.Place{}, core.Measured{}, err
	}
	return at, m, nil
}

func (b RemoteBudget) PruneOutbox(ctx context.Context, botID string) error {
	r, err := b.remote(ctx, botID)
	if err != nil {
		return nil
	}
	_, err = r.PruneOutbox(ctx, uint64(ShareKeepDays), ShareOutboxMaxBytes, ShareOutboxMaxFiles)
	return err
}
