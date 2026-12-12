package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	apishare "github.com/Eden-Sun/agents-manager/godaemon/internal/api/share"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/httpsrv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/portal"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/svgcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webui"
)

type shareWiring struct {
	sources    shareSources
	store      admin.Store
	conns      admin.Conns
	site       admin.LiveSiteEnv
	admin      admin.AdminDeps
	made       *shareMadeFolders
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
	if c.opts.live {
		return c.removeMadeShareFolder(path)
	}
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) || !strings.HasPrefix(clean, c.shadowRoot+string(filepath.Separator)) {
		if c.rt.Mode == ports.ModeLive {
			return c.removeMadeShareFolder(path)
		}
		return c.outbound.guard("刪除 shadow 目錄外的 " + path)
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
	c.share.sources = c.shareLiveSources()
	store := admin.Store{DB: c.store}
	conns := admin.Conns{
		Auth:     shareAuthority{c},
		IO:       admin.SSHTransport{Port: c.rt.HostExec},
		Links:    shareLinks{c},
		Instance: c.shareInstance,
		Missing:  c.shareRemoteMissing,
	}
	site := admin.LiveSiteEnv{Store: store, Conns: conns, DataDir: c.dataRoot()}
	wireShareBudget(c.rt.Mode, site)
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
	web, err := webui.FS()
	if err != nil {
		return err
	}
	env := portal.LiveEnv{
		SiteAttachments: portal.SiteAttachments{Store: c.store, Sites: site, DataDir: c.dataRoot()},
		Cfg:             shareConfig{c},
		Links:           shareBotLinks{c},
		Prompts:         sharePrompts{c},
	}
	checker := svgcheck.New(shareSVG{svgcheck.OutboxReader{Sites: site, Bots: store, DataDir: c.dataRoot()}, c}, sharecore.NewSvgTracker())
	pdeps := portal.Deps{
		Store:    c.store,
		Locks:    c.state.BotLocks,
		Bus:      c.bus,
		Env:      env,
		Embedded: webui.NewFiles(web).Serve,
		SvgCheck: checker.SpawnCheck,
		Shutdown: c.state.Shutdown(),
	}
	c.share = shareWiring{
		sources:    c.share.sources,
		store:      store,
		conns:      conns,
		site:       site,
		admin:      admin.AdminDeps{Store: store, Cfg: shareConfig{c}, Local: local, Hosts: conns, Home: home, DataDir: c.dataRoot(), RemoveAll: c.shareRemoveAll, Created: c.shareFolderMade, Kept: c.shareFolderKept, Canonicalize: filepath.EvalSymlinks},
		made:       &shareMadeFolders{},
		prepare:    admin.PrepareDeps{Store: store, Local: local, Sites: site},
		keep:       admin.KeepDeps{Store: store, Sites: site, Local: local, Kick: portal.Kick},
		ids:        admin.LiveIdentities{Lookup: shareIdentities{c}},
		models:     admin.LiveModels{Lister: shareModels{c}},
		env:        env,
		portalDeps: pdeps,
		portal:     portal.New(pdeps),
	}
	c.configureShareAPI()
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
	ln, err := c.outbound.listen(ctx, addr, true)
	if err != nil {
		slog.Error("share portal not started: bind failed", "addr", addr.String(), "error", err)
		<-ctx.Done()
		return
	}
	srv := httpsrv.New(c.share.portal.Handler())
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
	full, err := sharecore.Sweep(ctx, c.store, c.dataRoot())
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

func (c *core) shareLiveSources() shareSources {
	return shareSources{
		local: admin.CoreLocalShare{
			Prompt:     c.installLocalSharePrompt,
			MarkKeep:   func(bot string) { admin.MarkLocalShareKeep(c.dataRoot(), bot) },
			UnmarkKeep: func(bot string) { admin.UnmarkLocalShareKeep(c.dataRoot(), bot) },
		},
		remind:     c.remindShareBot,
		notifyFull: c.notifyShareFull,
		authority:  c.hosts.auth,
		links:      shareHostLinks{c},
		identities: shareIdentityEnv{c},
		models:     shareModelList{c},
		prompts:    shareTurns{c},
		botLinks:   shareSessions{c},
		settings:   c.shareConfigSettings,
		instance:   c.shareInstanceSource(),
	}
}

func (c *core) shareInstanceSource() func() (string, bool) {
	slug := c.rt.RuntimeMeta.Instance()
	return func() (string, bool) { return slug, slug != "" }
}

func realDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return abs, nil
	}
	return real, err
}

func instanceSlug(dataDir string) (string, bool, error) {
	dir, err := realDir(dataDir)
	if err != nil {
		return "", false, err
	}
	official, err := realDir(defaultDataDir())
	if err != nil {
		return "", false, err
	}
	if dir == official {
		return "", false, nil
	}
	return fmt.Sprintf("%016x", launchrev.FNV1a64(strings.ToValidUTF8(dir, "\ufffd"))), true, nil
}

func (c *core) configureShareAPI() {
	apishare.Configure(apishare.Runtime{Store: c.store, Admin: c.share.admin, Locks: c.state.BotLocks, Kick: portal.Kick, Emit: c.apiEmit})
	c.onShutdown = append(c.onShutdown, apishare.Reset)
}

func (c *core) shareConfigSettings() (shareSettings, bool) {
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		c.log.Warn("share settings unreadable", "error", err)
		return shareSettings{}, false
	}
	return shareSettings{baseURL: cfg.Share.BaseURL, foldersRoot: cfg.Share.FoldersRoot, listen: cfg.Share.Listen}, true
}

type shareHostLinks struct{ c *core }

func (l shareHostLinks) Connected(host string) bool {
	st, known := l.c.hosts.link.StatusOf(host)
	return known && st.Connected
}

func (l shareHostLinks) RemotePath(host string) string {
	entry, ok := l.c.hosts.auth.Resolve(host)
	if !ok {
		return ""
	}
	return entry.Cfg.RemotePath
}

type shareSessions struct{ c *core }

func (s shareSessions) BotConnected(ctx context.Context, botID string) (bool, error) {
	return s.c.hosts.sessions.BotConnected(ctx, botID), nil
}

type shareIdentityEnv struct{ c *core }

func (i shareIdentityEnv) LocalIdentityEnv(name string) (map[string]string, bool) {
	id, err := i.c.hosts.identities.IdentityForHost(i.c.lifetime(), hosts.LocalHost, name)
	if err != nil {
		i.c.log.Warn("share identity lookup failed", "identity", name, "error", err)
		return nil, false
	}
	if id == nil || id.Env == nil {
		return map[string]string{}, true
	}
	return id.Env, true
}

type shareModelList struct{ c *core }

func (m shareModelList) List(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error) {
	list, err := m.c.lcRun.launcher.Models(ctx, host, kind, identity, refresh)
	if err != nil {
		return nil, err
	}
	raw, err := serdejson.Marshal(list)
	if err != nil {
		return nil, err
	}
	v, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		return nil, err
	}
	out, _ := v.(map[string]any)
	return out, nil
}

func shareGateErr(err error) error {
	var lc *ports.LcError
	if errors.As(err, &lc) && lc.Kind == ports.LcUnavailable && lc.Body["reason"] == "not_wired" {
		return fmt.Errorf("%w: %s", errShareSeam, lc.Message)
	}
	return err
}

type shareTurns struct{ c *core }

func (t shareTurns) PromptShare(ctx context.Context, botID, composed, crid, token string) (ports.PromptOut, error) {
	if err := (apiPrompts(t)).startingGate(ctx, botID, promptShape{queueIfBusy: true}); err != nil {
		return ports.PromptOut{}, shareGateErr(err)
	}
	from := agentrelay.ShareSender
	return t.c.lcRun.start.PromptStartingOrQueueWithShareToken(ctx, botID, composed, crid, nil, start.Relay{From: &from, QueueClass: ports.QueueClassUser}, true, token)
}

func (c *core) remindShareBot(ctx context.Context, botID, text, crid string) error {
	if err := (apiPrompts{c}).startingGate(ctx, botID, promptShape{queueIfBusy: true}); err != nil {
		return shareGateErr(err)
	}
	from := agentrelay.DaemonSender
	_, err := c.lcRun.start.PromptStartingOrQueue(ctx, botID, text, crid, nil, start.Relay{From: &from, Daemon: true, QueueClass: ports.QueueClassDaemonNotice}, true)
	return err
}

const (
	shareFullPrefix = "分享空間滿了："
	shareFullReason = "share_storage_full"
	shareFullAction = "只是通知，daemon 沒有刪任何檔：請擁有者整理這顆分享 bot 的工作目錄或 outbox。"
)

func shareFullText(m sharecore.Measured) string {
	const mib = 1024 * 1024
	why := fmt.Sprintf("已達 %d MiB 上限。", uint64(sharecore.SandboxMaxBytes)/mib)
	if m.Truncated {
		why = "工作目錄或 outbox 的目錄太深或檔案太多，量不完（數字只是下限，所以先擋下）。"
	}
	return fmt.Sprintf("%s工作目錄 %d MiB＋輸出 %d MiB，%s新的分享訊息會被擋下（507 share_storage_full），分享頁顯示「空間滿了」。請整理工作目錄或 outbox（daemon 不會自動刪工作目錄的檔）；清掉後約 1 分鐘內恢復。",
		shareFullPrefix, m.WorkspaceBytes/mib, m.OutboxBytes/mib, why)
}

func (c *core) notifyShareFull(ctx context.Context, botID string, _ uint64) error {
	m, _, ok := sharecore.Cached(botID)
	if !ok {
		return fmt.Errorf("share bot %s has no measurement to report", botID)
	}
	text := shareFullText(m)
	told := c.tellShareOwner(ctx, botID, text)
	key := "ops_alert:daemon:" + shareFullReason + ":" + botID + ":" + time.Now().UTC().Format(time.DateOnly)
	_, _, err := supervisorinbox.PushOpsAlert(ctx, c.store, key, nil, supervisorinbox.OpsAlertPayload(shareFullReason, botID, nil, text, shareFullAction))
	if err != nil {
		err = fmt.Errorf("could not queue the share_storage_full ops_alert: %w", err)
	}
	return errors.Join(told, err)
}

func (c *core) tellShareOwner(ctx context.Context, botID, text string) error {
	conv, err := db.EnsureConversationID(ctx, c.store, botID)
	if err != nil {
		return fmt.Errorf("could not find the share bot's conversation: %w", err)
	}
	told := false
	if err := c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT 1 FROM messages WHERE conversation_id = ? AND role = 'system' AND content LIKE ? AND created_at >= ? LIMIT 1",
			conv, shareFullPrefix+"%", db.IsoIn(-24*3600))
		if err != nil {
			return err
		}
		defer rows.Close()
		told = rows.Next()
		return rows.Err()
	}); err != nil {
		c.log.Warn("could not check whether the share owner was already told", "bot", botID, "error", err)
	} else if told {
		return nil
	}
	get := c.lcRun.peers.Messages
	if get == nil || get() == nil {
		return fmt.Errorf("%w: messages service", errShareSeam)
	}
	if _, err := get().Insert(ctx, messages.NewMessage{ConversationID: conv, Role: "system", Content: text, Source: "system"}); err != nil {
		return fmt.Errorf("could not tell the owner the share sandbox is full: %w", err)
	}
	return nil
}
