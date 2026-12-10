package main

import (
	"context"
	"errors"
	"io"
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
)

type shareWiring struct {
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

var errShareSeam = errors.New("go-p3：這個依賴的來源還沒接線")

func (c *core) shareAuthority() admin.HostFences          { return nil }
func (c *core) shareLinks() admin.HostLinks               { return nil }
func (c *core) shareStreams() admin.StreamPort            { return nil }
func (c *core) shareIdentityLookup() admin.IdentityLookup { return nil }
func (c *core) shareModelLister() admin.ModelLister       { return nil }
func (c *core) sharePrompts() portal.SharePrompts         { return nil }
func (c *core) shareBotLinks() portal.BotLinks            { return nil }
func (c *core) shareSettings() (shareSettings, bool)      { return shareSettings{}, false }

type shareSettings struct {
	baseURL     *string
	foldersRoot *string
	listen      *string
}

type shareAuthority struct{ c *core }

func (a shareAuthority) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	auth := a.c.shareAuthority()
	if auth == nil {
		return false, errShareSeam
	}
	return auth.RunIfCurrent(ctx, fence, fn)
}

func (a shareAuthority) IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error) {
	auth := a.c.shareAuthority()
	if auth == nil {
		return false, errShareSeam
	}
	return auth.IsCurrent(ctx, fence)
}

func (a shareAuthority) Home(ctx context.Context, fence ports.HostFence) (string, error) {
	auth := a.c.shareAuthority()
	if auth == nil {
		return "", errShareSeam
	}
	return auth.Home(ctx, fence)
}

func (a shareAuthority) Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	auth := a.c.shareAuthority()
	if auth == nil {
		return nil, errShareSeam
	}
	return auth.Fence(ctx, host)
}

type shareLinks struct{ c *core }

func (l shareLinks) Connected(host string) bool {
	links := l.c.shareLinks()
	return links != nil && links.Connected(host)
}

func (l shareLinks) RemotePath(host string) string {
	if links := l.c.shareLinks(); links != nil {
		return links.RemotePath(host)
	}
	return ""
}

type shareExec struct{ c *core }

func (e shareExec) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	return e.c.rt.HostExec.Exec(ctx, fence, cmd, stdin)
}

type shareStreams struct{ c *core }

func (s shareStreams) ExecStream(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (io.ReadCloser, error) {
	streams := s.c.shareStreams()
	if streams == nil {
		return nil, admin.ErrStreamUnsupported
	}
	return streams.ExecStream(ctx, fence, cmd, stdin)
}

type shareIdentities struct{ c *core }

func (i shareIdentities) LocalIdentityEnv(name string) (map[string]string, bool) {
	lookup := i.c.shareIdentityLookup()
	if lookup == nil {
		return nil, false
	}
	return lookup.LocalIdentityEnv(name)
}

type shareModels struct{ c *core }

func (m shareModels) List(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error) {
	lister := m.c.shareModelLister()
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

func (l shareBotLinks) BotConnected(ctx context.Context, botID string) bool {
	links := l.c.shareBotLinks()
	return links != nil && links.BotConnected(ctx, botID)
}

type sharePrompts struct{ c *core }

func (p sharePrompts) PromptShare(ctx context.Context, botID, composed, crid, token string) (ports.PromptOut, error) {
	prompts := p.c.sharePrompts()
	if prompts == nil {
		return ports.PromptOut{}, errShareSeam
	}
	return prompts.PromptShare(ctx, botID, composed, crid, token)
}

func (c *core) shareInstance() (string, bool) { return "", false }

func (c *core) shareRemoveAll(path string) error {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) || !strings.HasPrefix(clean, c.shadowRoot+string(filepath.Separator)) {
		return c.deny.refuse("刪除 shadow 目錄外的 " + path)
	}
	return os.RemoveAll(clean)
}

func wireShare(c *core) error {
	store := admin.Store{DB: c.store}
	conns := admin.Conns{
		Auth:     shareAuthority{c},
		IO:       admin.HostTransport{Port: shareExec{c}, Streams: shareStreams{c}},
		Links:    shareLinks{c},
		Instance: c.shareInstance,
	}
	site := admin.LiveSiteEnv{Store: store, Conns: conns, DataDir: c.shadowRoot}
	local := admin.CoreLocalShare{}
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
	pdeps := portal.Deps{
		Store: c.store,
		Locks: c.state.BotLocks,
		Bus:   c.bus,
		Env:   env,
		Page:  func(context.Context) ([]byte, string, bool) { return nil, "", false },
		SvgCheck: func(botID string, _ []sharecore.SvgListFile) {
			slog.Debug("svg_check 尚未移植，略過這次檢查", "bot", botID)
		},
	}
	c.share = shareWiring{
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
	c.loops = append(c.loops,
		loop{name: "share-portal-listener", run: c.sharePortalListener},
		loop{name: "share-budget-ticker", run: c.shareBudgetTicker},
		loop{name: "share-outbox-keeper", run: c.shareOutboxKeeper},
	)
	return nil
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
		slog.Warn("分享空間滿了；通知擁有者的路徑尚未接線", "bot", f.BotID, "bytes", f.Measured.Total())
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
