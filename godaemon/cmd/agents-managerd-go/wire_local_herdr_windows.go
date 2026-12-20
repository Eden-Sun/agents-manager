//go:build windows

package main

import (
	"context"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostcrud"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/winenv"
)

var bringUpLocalMu sync.Mutex

func (c *core) syncLocalHerdrAfterBringUp(ctx context.Context, herdrErr string) {
	if herdrErr != "" || c.hosts.conns == nil || c.hosts.conns.mgr == nil {
		return
	}
	c.hosts.conns.mgr.Reconnect(ctx, hosts.LocalHost)
}

func (c *core) localHerdrBringUp() func(context.Context) {
	return func(ctx context.Context) {
		c.bringUpLocalHerdr(ctx)
	}
}

func (c *core) bringUpLocalHerdr(ctx context.Context) string {
	bringUpLocalMu.Lock()
	defer bringUpLocalMu.Unlock()

	client := c.defaultHerdrClient(c.herdrSess)
	if client == nil {
		return "local herdr client not configured"
	}
	ping := func() error {
		pctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_, err := client.PingContext(pctx)
		return err
	}
	lastErr := ping()
	if lastErr == nil {
		return ""
	}

	path := winenv.Find("herdr")
	if path == "" {
		return lastErr.Error()
	}
	if old, known := winenv.HerdrIsOld(winenv.VersionOf(ctx, path)); known && old {
		return lastErr.Error()
	}
	if c.herdrSess == "default" {
		return lastErr.Error()
	}
	if ctx.Err() != nil {
		return lastErr.Error()
	}
	if _, err := herdr.StartServer(c.herdrSess, c.opts.dataDir, nil, path); err != nil {
		if c.log != nil {
			c.log.Warn("herdr is installed but could not be started", "error", err)
		}
		return err.Error()
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := ping(); err == nil {
			return ""
		} else {
			lastErr = err
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return lastErr.Error()
		}
		select {
		case <-ctx.Done():
			return lastErr.Error()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (c *core) withLocalHerdrRecheck(e hostcrud.Env) hostcrud.Env {
	refresh := e.RefreshTools
	if refresh == nil {
		return e
	}
	e.RefreshTools = func(ctx context.Context, host string) (map[string]any, error) {
		if host == hosts.LocalHost && c.hosts.conns != nil && c.hosts.conns.mgr != nil {
			if st, ok := c.hosts.conns.mgr.StatusOf(hosts.LocalHost); !ok || !st.Connected {
				if up, _, _ := c.hosts.conns.mgr.Reconnect(ctx, hosts.LocalHost); up {
					c.refreshHerdrVersion(ctx, hosts.LocalHost)
				}
			}
		}
		return refresh(ctx, host)
	}
	return e
}
