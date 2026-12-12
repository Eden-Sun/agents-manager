package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/extaccess"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrport"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/httpsrv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keyfile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/paneidentity"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

var pendingPorts = mergeTables(supPendingPorts, projPendingPorts, botsPendingPorts, lifePendingPorts, hostPendingPorts, miscPendingPorts)

func newHerdrClient(socket string) *herdr.Client {
	return herdr.NewClient(socket)
}

type outboundPorts struct {
	http            ports.APIHTTPPort
	ssh             ports.SSHPort
	push            ports.PushHTTPClient
	stdio           ports.StdioSpawner
	deployGit       deploynow.Git
	deployActions   deploynow.Actions
	herdrRoutes     herdrport.Routes
	herdrSocket     func(context.Context, string) (*herdr.Client, error)
	listen          func(context.Context, netip.AddrPort, bool) (net.Listener, error)
	interfaces      func() ([]netip.Addr, error)
	previewLoopback func(context.Context, uint16) bool
	guard           func(string) error
}

func newRuntimeSet(c *core) ports.RuntimeSet {
	clock := apibotcore.NewLiveClock()
	files := localfs.New()
	meta := runtimeMeta{c: c}
	if c.opts.mode == ports.ModeLive {
		transport := apibotcore.NewLiveHTTP()
		routes := liveHerdrRoutes{c}
		git := deploynow.ExecGit{}
		c.outbound = outboundPorts{
			http:            transport,
			ssh:             hostexec.SSH{},
			push:            webpush.NewHTTPSender(&http.Client{Transport: transport, Timeout: webpush.SendTimeout}),
			stdio:           hostexec.Stdio{},
			deployGit:       git,
			deployActions:   deploynow.LiveActions{Git: git, Scheduler: deploynow.SchedulerKickForThisHost()},
			herdrRoutes:     routes,
			herdrSocket:     c.liveHerdrSocket,
			listen:          extaccess.BindListener,
			interfaces:      extaccess.Addresses,
			previewLoopback: c.livePreviewLoopback,
			guard:           func(string) error { return nil },
		}
		rt := ports.RuntimeSet{
			Mode: ports.ModeLive, DBContext: liveDB{conn: c.conn},
			Clock: clock, BotLock: c.state.BotLocks, BgTasks: c.state.Background,
			LocalFS: files, RuntimeMeta: meta,
			HostExec: hostexec.New(hostexec.Config{
				Local: files, Resolve: c.liveHostEntry, CurrentLocalGeneration: c.liveLocalGeneration,
			}),
		}
		return rt
	}
	replayHerdr, replayLLM := shadowReplayPorts()
	deny := c.deny
	c.outbound = outboundPorts{
		http:          deny,
		ssh:           deny,
		push:          deny,
		stdio:         deny,
		deployActions: shadowDeployActions{deny: deny},
		herdrRoutes:   shadowHerdrRoutes{c},
		herdrSocket:   func(context.Context, string) (*herdr.Client, error) { return nil, deny.refuse("讀 herdr socket") },
		listen: func(context.Context, netip.AddrPort, bool) (net.Listener, error) {
			return nil, deny.refuse("對外 listener")
		},
		interfaces:      func() ([]netip.Addr, error) { return nil, deny.refuse("列網路介面") },
		previewLoopback: func(context.Context, uint16) bool { _ = deny.refuse(previewLoopbackRefusal); return false },
		guard:           deny.refuse,
	}
	return ports.RuntimeSet{
		Mode:        ports.ModeReplay,
		DBContext:   shadowDB{conn: c.conn},
		Clock:       shadowClock{Clock: clock},
		BotLock:     shadowBotLock{BotLock: c.state.BotLocks},
		BgTasks:     shadowBgTasks{BgTasks: c.state.Background},
		HerdrPort:   replayHerdr,
		JudgeLLM:    replayLLM,
		HostExec:    deny,
		ProcEnv:     deny,
		PaneProbe:   deny,
		LocalFS:     shadowFS{FS: files, dir: c.shadowDir, path: c.shadowRoot, deny: deny},
		RuntimeMeta: meta,
	}
}

type shadowClock struct{ ports.Clock }

func (shadowClock) PortMode() ports.Mode { return ports.ModeReplay }

type shadowBotLock struct{ ports.BotLock }

func (shadowBotLock) PortMode() ports.Mode { return ports.ModeReplay }

type shadowBgTasks struct{ ports.BgTasks }

func (shadowBgTasks) PortMode() ports.Mode { return ports.ModeReplay }

type runtimeMeta struct{ c *core }

func (m runtimeMeta) PortMode() ports.Mode { return m.c.opts.mode }
func (m runtimeMeta) DataDir() string      { return m.c.dataRoot() }
func (m runtimeMeta) BotDir(botID ports.BotID) (string, error) {
	return ports.BotDirUnder(m.c.dataRoot(), botID)
}
func (m runtimeMeta) ExePath() string           { return m.c.opts.exe }
func (m runtimeMeta) ListenPort() uint16        { return m.c.opts.port }
func (m runtimeMeta) BootID() string            { return m.c.state.BootID() }
func (m runtimeMeta) Instance() string          { return m.c.instance }
func (m runtimeMeta) Isolated() bool            { return m.c.instance != "" }
func (m runtimeMeta) Shutdown() <-chan struct{} { return m.c.state.Shutdown() }

type denyPort struct {
	onRefusal func(string)
	calls     atomic.Int64
	mu        sync.Mutex
	by        map[string]int64
}

func (d *denyPort) refuse(what string) error {
	if d.onRefusal != nil {
		d.onRefusal(what)
	}
	d.calls.Add(1)
	d.mu.Lock()
	if d.by == nil {
		d.by = map[string]int64{}
	}
	d.by[what]++
	d.mu.Unlock()
	return ports.NewPortError(ports.PortUnavailable, "shadow 模式不對外："+what)
}

func (d *denyPort) Calls() int64 {
	if d == nil {
		return 0
	}
	return d.calls.Load()
}

func (d *denyPort) CallsFor(what string) int64 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.by[what]
}

func (*denyPort) PortMode() ports.Mode { return ports.ModeReplay }

func (d *denyPort) Exec(context.Context, ports.HostFence, string, []byte) (ports.ExecResult, error) {
	return ports.ExecResult{}, d.refuse("host exec")
}

func (d *denyPort) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return d.refuse("host write")
}

func (d *denyPort) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, d.refuse("host read")
}

func (d *denyPort) ExecSandboxed(context.Context, ports.SandboxSpec) (ports.ExecResult, error) {
	return ports.ExecResult{}, d.refuse("sandbox exec")
}

func (d *denyPort) ReadEnv(context.Context, ports.HostID, int32) (map[string]string, bool, error) {
	return nil, false, d.refuse("proc env")
}

func (d *denyPort) PostPush(context.Context, ports.PushHTTPRequest) (ports.PushHTTPResponse, error) {
	return ports.PushHTTPResponse{}, d.refuse("web push")
}

func (d *denyPort) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, d.refuse("api http")
}

type shadowFS struct {
	*localfs.FS
	dir  *os.Root
	path string
	deny *denyPort
}

func (shadowFS) PortMode() ports.Mode { return ports.ModeReplay }

func (f shadowFS) rel(path string) (string, error) {
	clean := filepath.Clean(path)
	if filepath.IsAbs(clean) {
		if rel, err := filepath.Rel(f.path, clean); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return rel, nil
		}
	}
	return "", f.deny.refuse("寫入 shadow 目錄外的 " + path)
}

func (f shadowFS) confine(path string, err error) error {
	if err != nil && strings.Contains(err.Error(), "escapes from parent") {
		return f.deny.refuse("寫入經 symlink 逃出 shadow 目錄的 " + path)
	}
	return err
}

func (f shadowFS) Chmod(ctx context.Context, path string, mode fs.FileMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rel, err := f.rel(path)
	if err != nil {
		return err
	}
	h, err := f.dir.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return f.confine(path, err)
	}
	defer h.Close()
	if err := f.soleLink(h, path); err != nil {
		return err
	}
	return h.Chmod(mode.Perm())
}

func (f shadowFS) soleLink(h *os.File, path string) error {
	st, err := h.Stat()
	if err != nil {
		return err
	}
	if st.IsDir() {
		return nil
	}
	if !st.Mode().IsRegular() {
		return &fs.PathError{Op: "open", Path: path, Err: fmt.Errorf("not a regular file: %w", fs.ErrInvalid)}
	}
	if db.NlinkFile(h, st) != 1 {
		return f.deny.refuse("操作與 shadow 目錄外共用 inode 的硬連結 " + path)
	}
	return nil
}

func (f shadowFS) MkdirAll(ctx context.Context, path string, perm fs.FileMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rel, err := f.rel(path)
	if err != nil {
		return err
	}
	return f.confine(path, f.dir.MkdirAll(rel, perm.Perm()))
}

func (f shadowFS) Rename(ctx context.Context, oldPath, newPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	from, err := f.rel(oldPath)
	if err != nil {
		return err
	}
	to, err := f.rel(newPath)
	if err != nil {
		return err
	}
	return f.confine(newPath, f.dir.Rename(from, to))
}

func (f shadowFS) Remove(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rel, err := f.rel(path)
	if err != nil {
		return err
	}
	return f.confine(path, f.dir.Remove(rel))
}

func (f shadowFS) WriteFileAtomic(ctx context.Context, path string, data []byte, mode fs.FileMode) error {
	return f.writeFileAtomic(ctx, path, data, mode, nil)
}

func (f shadowFS) WriteFileAtomicChecked(ctx context.Context, path string, data []byte, mode fs.FileMode, beforeRename func() error) error {
	return f.writeFileAtomic(ctx, path, data, mode, beforeRename)
}

func (f shadowFS) writeFileAtomic(ctx context.Context, path string, data []byte, mode fs.FileMode, beforeRename func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rel, err := f.rel(path)
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(rel), fmt.Sprintf(".%s.am-tmp.%d.%d", filepath.Base(rel), os.Getpid(), shadowTmpSeq.Add(1)))
	h, err := f.dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return f.confine(path, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = f.dir.Remove(tmp)
		}
	}()
	if _, err := h.Write(data); err != nil {
		_ = h.Close()
		return err
	}
	if err := h.Chmod(mode.Perm()); err != nil {
		_ = h.Close()
		return err
	}
	if err := h.Sync(); err != nil {
		_ = h.Close()
		return err
	}
	if err := h.Close(); err != nil {
		return err
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			return err
		}
	}
	if err := f.dir.Rename(tmp, rel); err != nil {
		return f.confine(path, err)
	}
	committed = true
	return nil
}

func (f shadowFS) openAppend(path string) (*os.File, error) {
	rel, err := f.rel(path)
	if err != nil {
		return nil, err
	}
	prior, err := f.dir.Lstat(rel)
	flags := os.O_RDWR | os.O_APPEND | syscall.O_NONBLOCK
	var h *os.File
	if errors.Is(err, fs.ErrNotExist) {
		h, err = f.dir.OpenFile(rel, flags|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			prior, err = f.dir.Lstat(rel)
		}
	}
	if err != nil {
		return nil, f.confine(path, err)
	}
	if prior != nil {
		if !prior.Mode().IsRegular() {
			return nil, &fs.PathError{Op: "open", Path: path, Err: fmt.Errorf("not a regular file: %w", fs.ErrInvalid)}
		}
		h, err = f.dir.OpenFile(rel, flags, 0)
	}
	if err != nil {
		return nil, f.confine(path, err)
	}
	st, err := h.Stat()
	if err == nil && (!st.Mode().IsRegular() || (prior != nil && !os.SameFile(prior, st))) {
		err = &fs.PathError{Op: "open", Path: path, Err: fmt.Errorf("not the expected regular file: %w", fs.ErrInvalid)}
	}
	if err == nil {
		err = f.soleLink(h, path)
	}
	if err != nil {
		_ = h.Close()
		return nil, err
	}
	return h, nil
}

func (f shadowFS) OpenAppendPrivate(ctx context.Context, path string) (ports.AppendHandle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h, err := f.openAppend(path)
	if err != nil {
		return nil, err
	}
	return localfs.AppendHandleOf(h), nil
}

func (f shadowFS) LockExclusive(ctx context.Context, path string) (io.Closer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h, err := f.openAppend(path)
	if err != nil {
		return nil, err
	}
	return localfs.LockOpened(ctx, h, path)
}

var shadowTmpSeq atomic.Uint64

type liveDB struct{ conn *sql.DB }

func (liveDB) PortMode() ports.Mode { return ports.ModeLive }
func (d liveDB) DB() *sql.DB        { return d.conn }
func (d liveDB) IsShadow() bool     { return db.IsShadow(d.conn) }

func (c *core) liveLocalGeneration() uint64 {
	if c.hosts.auth == nil {
		return 0
	}
	return c.hosts.auth.LocalGeneration()
}

func (c *core) liveHostEntry(host ports.HostID) (hostexec.HostEntry, bool) {
	if c.hosts.auth == nil {
		return hostexec.HostEntry{}, false
	}
	return c.hosts.auth.Resolve(host)
}

type liveHerdrRoutes struct{ c *core }

func (r liveHerdrRoutes) HostClient(host ports.HostID) (*herdr.Client, bool) {
	c := r.c
	if c.hosts.conns == nil || c.hosts.sessions == nil {
		return nil, false
	}
	_, known := c.hosts.sessions.SessionForHost(host)
	return c.hosts.conns.mgr.Client(host), known
}

func (r liveHerdrRoutes) SessionClient(host ports.HostID, session ports.SessionID) (*herdr.Client, bool) {
	client, known := r.HostClient(host)
	if !known {
		return nil, false
	}
	current, _ := r.c.hosts.sessions.SessionForHost(host)
	if session == current {
		return client, client != nil
	}
	if host != hosts.LocalHost || !validHerdrSession(session) {
		return nil, false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, false
	}
	return newHerdrClient(herdr.SessionSocket(home, session)), true
}

func (c *core) wireHostPorts() {
	if c.rt.Mode == ports.ModeLive {
		if c.rt.HerdrPort == nil {
			c.rt.HerdrPort = &herdrport.Port{Authority: c.hosts.auth, Routes: c.outbound.herdrRoutes, Probe: herdrport.ProbeServer{Start: herdrport.StartProbeServer}}
		}
		if c.rt.PaneProbe == nil {
			c.rt.PaneProbe = memproc.NewLivePaneProbe(c.rt.HostRuntime, c.rt.HostExec, c.rt.LocalFS)
		}
		c.rt.ProcEnv = paneidentity.LiveProcEnv{Hosts: c.hosts.auth, Exec: c.rt.HostExec, Connected: c.mgrHosts().Connected}
		c.rt.JudgeLLM = judge.LiveLLM{Config: c.rt.ConfigReader, Keys: c.keyStore(), HTTP: c.outbound.http}
	}
}

func (c *core) liveHerdrSocket(ctx context.Context, socket string) (*herdr.Client, error) {
	if _, err := c.rt.LocalFS.Stat(ctx, socket); err != nil {
		return nil, upstreamText("herdr socket `" + socket + "` 不在了")
	}
	return newHerdrClient(socket), nil
}

func validHerdrSession(session string) bool {
	return session != "" && session != "." && session != ".." && !strings.ContainsAny(session, "/\\\x00")
}

func (c *core) defaultHerdrClient(session string) *herdr.Client {
	if c.rt.Mode != ports.ModeLive || !validHerdrSession(session) {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return newHerdrClient(herdr.SessionSocket(home, session))
}

func (c *core) livePreviewLoopback(ctx context.Context, port uint16) bool {
	if port == c.opts.port {
		return false
	}
	addr := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), port)
	ln, err := c.outbound.listen(ctx, addr, true)
	if err != nil {
		return false
	}
	srv := httpsrv.New(c.hosts.previewHandler(port))
	context.AfterFunc(c.lifetime(), func() { _ = srv.Close() })
	go func() { _ = srv.Serve(ln) }()
	return true
}

func (d *denyPort) Spawn(context.Context, ports.StdioSpec) (ports.StdioProcess, error) {
	return nil, d.refuse("codex app-server")
}

type shadowHerdrRoutes struct{ c *core }

func (r shadowHerdrRoutes) HostClient(host ports.HostID) (*herdr.Client, bool) {
	_, known := r.c.hosts.sessions.SessionForHost(host)
	return nil, known
}

func (r shadowHerdrRoutes) SessionClient(ports.HostID, ports.SessionID) (*herdr.Client, bool) {
	_ = r.c.outbound.guard("herdr client")
	return nil, false
}

func (d *denyPort) StartMaster(_ context.Context, host string, _ []string) (ports.SSHMaster, error) {
	return nil, d.refuse("ssh master " + host)
}

func (d *denyPort) Control(context.Context, []string) ([]byte, error) {
	return nil, d.refuse("ssh control")
}

func (d *denyPort) Dump(context.Context, ports.HostID) (string, error) {
	return "", d.refuse("pane probe dump")
}

func (d *denyPort) ShellTree(context.Context, ports.HostID, int32) (string, error) {
	return "", d.refuse("pane probe shell tree")
}

func (d *denyPort) ListenPorts(context.Context, ports.HostID, []int32) ([]uint16, bool, error) {
	return nil, false, d.refuse("pane probe listen ports")
}

type claudeKeys struct{ c *core }

func (k claudeKeys) ClaudeKeyFile(context.Context) string {
	cfg, err := k.c.hosts.cfg.Get()
	if err != nil {
		return ""
	}
	return cfg.ClaudeAPI.KeyFile
}

func (k claudeKeys) ReadKey(ctx context.Context, path string) (string, error) {
	if k.c.rt.Mode != ports.ModeLive {
		return "", k.c.outbound.guard("讀 API 金鑰")
	}
	return keyfile.Store{Files: k.c.rt.LocalFS, Config: k.c.rt.ConfigReader}.ReadKey(ctx, path)
}

type sealedModelsAPI struct{ refuse func(string) error }

func (a sealedModelsAPI) ModelsPage(context.Context, string, *string) (any, error) {
	return nil, a.refuse("Anthropic Models API")
}

func (c *core) claudeModelsAPI() runaux.ClaudeModelsAPI {
	if c.rt.Mode != ports.ModeLive {
		return sealedModelsAPI{refuse: c.outbound.guard}
	}
	return anthropic.ModelsClient{HTTP: c.outbound.http}
}

func (c *core) wireScheduleClassifier() {
	if c.rt.Mode == ports.ModeLive {
		c.schedules.peers.ClaudeAPI = func() *claudeapi.API {
			_, api := c.claudeAPI(c.keyStore())
			return api
		}
	}
}

func (c *core) scheduleClassifier() schedcore.Model {
	if c.rt.Mode == ports.ModeReplay {
		return schedules.Unclassified{}
	}
	if peer := c.schedules.peers.ClaudeAPI; peer != nil {
		if api := peer(); api != nil {
			return schedules.APIModel{API: api}
		}
	}
	return nil
}

func (c *core) claudeAPI(keys keyfile.Store) (*aiConfig, *claudeapi.API) {
	if c.ai.api == nil {
		c.ai.http = c.outbound.http
		c.ai.config = &aiConfig{store: c.hosts.cfg, files: c.rt.LocalFS}
		c.ai.api = &claudeapi.API{
			Settings: c.ai.config, Keys: keys, Clock: c.rt.Clock, Ledger: &claudeapi.Ledger{},
			Claude: claudeapi.Client{API: anthropic.Client{HTTP: c.paidHTTPPort(), Clock: c.rt.Clock}},
			OpenAI: claudeapi.OpenAIClient{HTTP: c.paidHTTPPort()}, OpenAIEndpoint: openai.OfficialEndpoint,
			Gemini: claudeapi.GeminiClient{HTTP: c.paidHTTPPort()}, GeminiEndpoint: claudeapi.GeminiOfficialBase,
			Spend: &claudeapi.SpendLog{Files: c.rt.LocalFS, Clock: c.rt.Clock, Path: claudeapi.SpendPath(c.rt.RuntimeMeta.DataDir())},
		}
	}
	return c.ai.config, c.ai.api
}

type shadowDB struct{ conn *sql.DB }

func (shadowDB) PortMode() ports.Mode { return ports.ModeReplay }
func (d shadowDB) DB() *sql.DB        { return d.conn }
func (d shadowDB) IsShadow() bool     { return db.IsShadow(d.conn) }
