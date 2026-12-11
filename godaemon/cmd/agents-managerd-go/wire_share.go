package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/portal"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/svgcheck"
)

type shareWiring struct {
	sources    shareSources
	store      admin.Store
	conns      admin.Conns
	site       admin.LiveSiteEnv
	admin      admin.AdminDeps
	prepare    admin.PrepareDeps
	keep       admin.KeepDeps
	ids        admin.LiveIdentities
	models     admin.LiveModels
	env        portal.LiveEnv
	portalDeps portal.Deps
	portal     *portal.Portal
}

var errShareSeam = admin.ErrNotWired

type shareSources struct {
	local      admin.CoreLocalShare
	page       func(context.Context) ([]byte, string, bool)
	remind     func(context.Context, string, string, string) error
	notifyFull func(context.Context, string, uint64) error
	authority  admin.HostFences
	links      admin.HostLinks
	identities admin.IdentityLookup
	models     admin.ModelLister
	prompts    portal.SharePrompts
	botLinks   portal.BotLinks
	settings   func() (shareSettings, bool)
	instance   func() (string, bool)
}

func (c *core) shareSettings() (shareSettings, bool) {
	if c.share.sources.settings == nil {
		return shareSettings{}, false
	}
	return c.share.sources.settings()
}

type shareSettings struct {
	baseURL     *string
	foldersRoot *string
	listen      *string
}

type shareAuthority struct{ c *core }

func (a shareAuthority) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	auth := a.c.share.sources.authority
	if auth == nil {
		return false, errShareSeam
	}
	return auth.RunIfCurrent(ctx, fence, fn)
}

func (a shareAuthority) IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error) {
	auth := a.c.share.sources.authority
	if auth == nil {
		return false, errShareSeam
	}
	return auth.IsCurrent(ctx, fence)
}

func (a shareAuthority) Home(ctx context.Context, fence ports.HostFence) (string, error) {
	auth := a.c.share.sources.authority
	if auth == nil {
		return "", errShareSeam
	}
	return auth.Home(ctx, fence)
}

func (a shareAuthority) Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	auth := a.c.share.sources.authority
	if auth == nil {
		return nil, errShareSeam
	}
	return auth.Fence(ctx, host)
}

type shareLinks struct{ c *core }

func (l shareLinks) Connected(host string) bool {
	links := l.c.share.sources.links
	return links != nil && links.Connected(host)
}

func (l shareLinks) RemotePath(host string) string {
	if links := l.c.share.sources.links; links != nil {
		return links.RemotePath(host)
	}
	return ""
}

type shareExec struct{ c *core }

func (e shareExec) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	return e.c.rt.HostExec.Exec(ctx, fence, cmd, stdin)
}

type shareIdentities struct{ c *core }

func (i shareIdentities) LocalIdentityEnv(name string) (map[string]string, bool) {
	lookup := i.c.share.sources.identities
	if lookup == nil {
		return nil, false
	}
	return lookup.LocalIdentityEnv(name)
}

type shareModels struct{ c *core }

func (m shareModels) List(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error) {
	lister := m.c.share.sources.models
	if lister == nil {
		return nil, errShareSeam
	}
	return lister.List(ctx, host, kind, identity, refresh)
}

type shareConfig struct{ c *core }

func (s shareConfig) ShareBaseURL(context.Context) (*string, error) {
	cfg, ok := s.c.shareSettings()
	if !ok {
		return nil, errShareSeam
	}
	return cfg.baseURL, nil
}

func (s shareConfig) FoldersRoot(context.Context) (*string, error) {
	cfg, ok := s.c.shareSettings()
	if !ok {
		return nil, errShareSeam
	}
	return cfg.foldersRoot, nil
}

type shareBotLinks struct{ c *core }

func (l shareBotLinks) BotConnected(ctx context.Context, botID string) (bool, error) {
	links := l.c.share.sources.botLinks
	if links == nil {
		return false, fmt.Errorf("%w: bot links", errShareSeam)
	}
	return links.BotConnected(ctx, botID)
}

type sharePrompts struct{ c *core }

func (p sharePrompts) PromptShare(ctx context.Context, botID, composed, crid, token string) (ports.PromptOut, error) {
	prompts := p.c.share.sources.prompts
	if prompts == nil {
		return ports.PromptOut{}, errShareSeam
	}
	return prompts.PromptShare(ctx, botID, composed, crid, token)
}

func (c *core) shareRemoteMissing() string {
	src := c.share.sources
	switch {
	case src.authority == nil:
		return "host authority"
	case src.links == nil:
		return "host links"
	case src.instance == nil:
		return "share instance"
	}
	return ""
}

func (c *core) shareInstance() (string, bool) {
	if c.share.sources.instance == nil {
		return "", false
	}
	return c.share.sources.instance()
}

func (c *core) shareRemoveAll(path string) error {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) || !strings.HasPrefix(clean, c.shadowRoot+string(filepath.Separator)) {
		return c.deny.refuse("刪除 shadow 目錄外的 " + path)
	}
	relative, err := filepath.Rel(c.shadowRoot, clean)
	if err != nil {
		return err
	}
	return c.shadowDir.RemoveAll(relative)
}

type shareSVG struct {
	svgcheck.OutboxReader
	c *core
}

func (s shareSVG) AlreadySent(ctx context.Context, id string) bool {
	return svgcheck.AlreadySentIn(ctx, s.c.conn, id)
}
func (s shareSVG) RemindBot(ctx context.Context, bot, text, id string) error {
	if s.c.share.sources.remind == nil {
		return errShareSeam
	}
	return s.c.share.sources.remind(ctx, bot, text, id)
}

func wireShare(c *core) error {
	store := admin.Store{DB: c.store}
	conns := admin.Conns{
		Auth:     shareAuthority{c},
		IO:       admin.SSHTransport{Port: c.rt.HostExec},
		Links:    shareLinks{c},
		Instance: c.shareInstance,
		Missing:  c.shareRemoteMissing,
	}
	site := admin.LiveSiteEnv{Store: store, Conns: conns, DataDir: c.shadowRoot}
	local := admin.CoreLocalShare{
		MarkKeep: func(bot string) {
			if f := c.share.sources.local.MarkKeep; f != nil {
				f(bot)
			} else {
				c.log.Warn("share keep", "error", errShareSeam, "bot", bot)
			}
		},
		UnmarkKeep: func(bot string) {
			if f := c.share.sources.local.UnmarkKeep; f != nil {
				f(bot)
			} else {
				c.log.Warn("share unkeep", "error", errShareSeam, "bot", bot)
			}
		},
		Prompt: func(bot string, data []byte) (string, error) {
			if f := c.share.sources.local.Prompt; f != nil {
				return f(bot, data)
			}
			return "", errShareSeam
		},
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	env := portal.LiveEnv{
		SiteAttachments: portal.SiteAttachments{Store: c.store, Sites: site, DataDir: c.shadowRoot},
		Cfg:             shareConfig{c},
		Links:           shareBotLinks{c},
		Prompts:         sharePrompts{c},
	}
	checker := svgcheck.New(shareSVG{svgcheck.OutboxReader{Sites: site, Bots: store, DataDir: c.shadowRoot}, c}, sharecore.NewSvgTracker())
	pdeps := portal.Deps{
		Store: c.store,
		Locks: c.state.BotLocks,
		Bus:   c.bus,
		Env:   env,
		Page: func(ctx context.Context) ([]byte, string, bool) {
			if page := c.share.sources.page; page != nil {
				return page(ctx)
			}
			return nil, "", false
		},
		SvgCheck: checker.SpawnCheck,
	}
	c.share = shareWiring{
		sources:    c.share.sources,
		store:      store,
		conns:      conns,
		site:       site,
		admin:      admin.AdminDeps{Store: store, Cfg: shareConfig{c}, Local: local, Hosts: conns, Home: home, DataDir: c.shadowRoot, RemoveAll: c.shareRemoveAll, Canonicalize: filepath.EvalSymlinks},
		prepare:    admin.PrepareDeps{Store: store, Local: local, Sites: site},
		keep:       admin.KeepDeps{Store: store, Sites: site, Local: local, Kick: portal.Kick},
		ids:        admin.LiveIdentities{Lookup: shareIdentities{c}},
		models:     admin.LiveModels{Lister: shareModels{c}},
		env:        env,
		portalDeps: pdeps,
		portal:     portal.New(pdeps),
	}
	listener := c.sharePortalListener
	if c.rt.Mode != ports.ModeLive {
		listener = c.sharePortalSealed
	}
	c.loops = append(c.loops,
		loop{name: "share-portal-listener", run: listener},
		loop{name: "share-budget-ticker", run: c.shareBudgetTicker},
		loop{name: "share-outbox-keeper", run: c.shareOutboxKeeper},
	)
	return nil
}

func (c *core) sharePortalSealed(ctx context.Context) {
	if cfg, ok := c.shareSettings(); ok && cfg.listen != nil && strings.TrimSpace(*cfg.listen) != "" {
		slog.Info("share portal not started: shadow mode never binds", "listen", *cfg.listen)
	}
	<-ctx.Done()
}

func (c *core) sharePortalListener(ctx context.Context) {
	cfg, ok := c.shareSettings()
	if !ok || cfg.listen == nil || strings.TrimSpace(*cfg.listen) == "" {
		<-ctx.Done()
		return
	}
	addr, err := portal.CheckListen(*cfg.listen, c.opts.port)
	if err != nil {
		slog.Error("share portal not started", "listen", *cfg.listen, "error", err)
		<-ctx.Done()
		return
	}
	ln, err := net.Listen("tcp", addr.String())
	if err != nil {
		slog.Error("share portal not started: bind failed", "addr", addr.String(), "error", err)
		<-ctx.Done()
		return
	}
	srv := &http.Server{Handler: c.share.portal.Handler(), ReadHeaderTimeout: 10 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("share portal stopped", "error", err)
		}
	}()
	slog.Info("share portal listening", "addr", addr.String())
	<-ctx.Done()
	stop, cancel := context.WithTimeout(context.Background(), c.httpWait)
	defer cancel()
	if err := srv.Shutdown(stop); err != nil {
		_ = srv.Close()
	}
	<-done
}

func (c *core) shareBudgetTick(ctx context.Context) {
	admin.DrainKeepPending(ctx, c.share.keep)
	full, err := sharecore.Sweep(ctx, c.store, c.shadowRoot)
	if err != nil {
		slog.Warn("share budget sweep failed", "error", err)
		return
	}
	for _, f := range full {
		notify := c.share.sources.notifyFull
		if notify == nil {
			slog.Warn("share budget notification", "bot", f.BotID, "error", errShareSeam)
			continue
		}
		if err := notify(ctx, f.BotID, f.Measured.Total()); err != nil {
			slog.Warn("share budget notification", "bot", f.BotID, "error", err)
		}
	}
}

func (c *core) shareBudgetTicker(ctx context.Context) {
	t := time.NewTicker(sharecore.RefreshEvery)
	defer t.Stop()
	for {
		c.shareBudgetTick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (c *core) shareOutboxKeeper(ctx context.Context) {
	admin.KeepShareOutboxes(ctx, c.share.keep)
}
