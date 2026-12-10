package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/extaccess"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/preview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type hostsWiring struct {
	cfg      *config.Store
	reader   *config.Reader
	auth     *hostauth.Manager
	tools    *tools.Cache
	sessions *hostwire.Sessions
	external *extaccess.Access
}

type replayConfigReader struct{ *config.Reader }

func (replayConfigReader) PortMode() ports.Mode { return ports.ModeReplay }

type replayPaneProbe struct{ *memproc.LivePaneProbe }

func (replayPaneProbe) PortMode() ports.Mode { return ports.ModeReplay }

type replayConns struct{}

func (replayConns) StatusOf(string) (mgr.Status, bool) {
	return mgr.Status{Error: "shadow 模式不連主機"}, true
}

type lifetime struct {
	context.Context
	done <-chan struct{}
}

func (l lifetime) Done() <-chan struct{} { return l.done }

func (l lifetime) Err() error {
	select {
	case <-l.done:
		return context.Canceled
	default:
		return nil
	}
}

func (c *core) lifetime() context.Context {
	return lifetime{Context: context.Background(), done: c.state.Shutdown()}
}

func shadowConfigPath(c *core) (string, error) {
	path := filepath.Join(c.shadowRoot, "config.toml")
	if _, err := os.Stat(path); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return path, err
	}
	live, err := os.ReadFile(filepath.Join(c.opts.dataDir, "config.toml"))
	if errors.Is(err, fs.ErrNotExist) {
		live = nil
	} else if err != nil {
		return "", err
	}
	return path, c.rt.LocalFS.WriteFileAtomic(context.Background(), path, live, 0o600)
}

func wireHosts(c *core) error {
	ctx := context.Background()
	path, err := shadowConfigPath(c)
	if err != nil {
		return fmt.Errorf("shadow config: %w", err)
	}
	store, err := config.OpenShadowStore(ctx, path, c.rt.LocalFS)
	if err != nil {
		return err
	}
	reader, err := config.OpenReader(ctx, path, c.rt.LocalFS)
	if err != nil {
		return err
	}
	cfg, err := store.Get()
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	auth := hostauth.New(home, hostauth.Hooks{})
	auth.SetExec(c.deny)
	sessions := &hostwire.Sessions{
		Store: c.store, Auth: auth, Conns: replayConns{},
		LocalSession: cfg.Server.HerdrSession, DefaultConnected: new(atomic.Bool),
	}
	external := extaccess.New(extaccess.Deps{
		Config: store,
		Port:   c.opts.port,
		Listen: func(context.Context, netip.AddrPort, bool) (net.Listener, error) {
			return nil, c.deny.refuse("對外 listener")
		},
		Interfaces:  func() ([]netip.Addr, error) { return nil, c.deny.refuse("列網路介面") },
		PreviewPort: func() uint16 { return preview.DefaultProxyPort },
		PreviewLoopback: func(context.Context, uint16) bool {
			_ = c.deny.refuse("預覽 loopback listener")
			return false
		},
		Handler:               func(uint16) http.Handler { return http.NotFoundHandler() },
		RestrictLocalPreviews: func(context.Context) {},
		Shutdown:              c.lifetime(),
	}, false)
	c.hosts = hostsWiring{cfg: store, reader: reader, auth: auth, tools: tools.NewCache(), sessions: sessions, external: external}

	c.rt.ConfigReader = replayConfigReader{reader}
	c.rt.HostRuntime = hostwire.Runtime{Mode: ports.ModeReplay, Sessions: sessions}
	c.rt.DaemonConnection = hostwire.Connection{Mode: ports.ModeReplay, Sessions: sessions}
	c.rt.KindProbe = hostwire.KindProbe{Mode: ports.ModeReplay, Auth: auth, Exec: c.deny}
	panes := hostwire.PaneReader{Mode: ports.ModeReplay, Sessions: sessions, Herdr: c.rt.HerdrPort}
	c.rt.RunPaneReader = panes
	c.rt.StyledPaneReader = panes
	c.rt.PaneProbe = replayPaneProbe{memproc.NewLivePaneProbe(c.rt.HostRuntime, c.deny, c.rt.LocalFS)}

	cclass.Configure(cclass.Runtime{
		Store:      c.store,
		Config:     store,
		External:   external,
		Now:        time.Now,
		Background: c.lifetime(),
	})
	c.onShutdown = append(c.onShutdown, cclass.Reset)

	c.recover = append(c.recover,
		step{order: 10, name: "external-access-start", run: func(ctx context.Context) error {
			external.Start(ctx, false)
			return nil
		}},
		step{order: 80, name: "hosts-apply-config", run: func(context.Context) error {
			cfg, err := store.Get()
			if err != nil {
				return err
			}
			auth.Apply(hostwire.HostCfgs(cfg.Hosts))
			return nil
		}},
	)
	return nil
}
