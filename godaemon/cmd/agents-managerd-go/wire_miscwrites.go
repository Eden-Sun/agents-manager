package main

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/miscwrites"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keyfile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/clihooks"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

type miscWiring struct {
	push     *webpush.Service
	mem      *memproc.Service
	stopHook *miscwrites.StopHook

	translate *msgtranslate.Service
}

func init() {
	const later = "misc-writes 的五條推播路由不用這一項；推播迴圈（webpush-*、schedulePush）接線時補在同一顆 c.misc.push"
	for _, field := range []string{"ReadDelay", "LineWait"} {
		allowedNil["misc.push.d."+field] = later
	}
}

func wireMiscWrites(c *core) error {
	push, err := webpush.New(webpush.Deps{
		DataDir: c.shadowRoot, FS: c.rt.LocalFS, HTTP: c.pushSender(), Clock: c.rt.Clock, Tasks: c.rt.BgTasks, Store: c.store,
		PushSubject: c.pushSubject,
		ReadMarks:   webpush.DBReadMarks{DB: c.store},
		ResetSnooze: webpush.ResetSnooze{FS: c.rt.LocalFS, DataDir: c.shadowRoot},
		BlockedText: c.blockedText(),
		PushWorth:   pushWorth{c},
		Translator:  pushTranslator{c},
	})
	if err != nil {
		return err
	}
	stopHook, err := c.stopHook()
	if err != nil {
		return err
	}
	c.misc = miscWiring{
		push: push,
		mem: &memproc.Service{
			Hosts: memproc.HostList{Source: memHosts{c}}, Runtime: c.rt.HostRuntime, Exec: c.rt.HostExec, Probe: c.rt.PaneProbe,
			Bots: memproc.DBBots{DB: c.store}, DaemonExes: []string{filepath.Base(c.opts.exe)}, Emit: c.emitMem,
		},
		stopHook: stopHook,
	}
	miscwrites.Configure(miscwrites.Runtime{
		Push:      c.misc.push,
		Judge:     &miscwrites.JudgeSettings{Config: c.hosts.cfg, Keys: judgeKeys{c}, Files: c.rt.LocalFS},
		Collision: &miscwrites.Collision{Store: c.store, Schedule: c.scheduleClaimCheck},
		Mem:       &miscwrites.Mem{Service: c.misc.mem, Known: c.hostKnown, Panes: memPanes{c}},
		StopHook:  c.misc.stopHook,
	})
	c.onShutdown = append(c.onShutdown, miscwrites.Reset)
	return nil
}

func (c *core) pushSender() ports.PushHTTPClient {
	if c.rt.Mode != ports.ModeLive {
		return c.deny
	}
	return webpush.NewHTTPSender(nil)
}

func (c *core) pushSubject(context.Context) string {
	cfg, err := c.hosts.cfg.Get()
	if err != nil || cfg.Server.PushSubject == nil {
		return ""
	}
	return *cfg.Server.PushSubject
}

func (c *core) hostKnown(ctx context.Context, host string) bool {
	fence, err := c.hosts.auth.CurrentFence(ctx, host)
	return err == nil && fence != nil
}

func (c *core) emitMem(_ context.Context, snap memproc.MemSnapshot) {
	raw, err := serdejson.Marshal(snap)
	var payload map[string]any
	if err == nil {
		err = serdejson.Unmarshal(raw, &payload)
	}
	if err != nil {
		c.log.Warn("mem snapshot was not published", "error", err)
		return
	}
	c.apiEmit(eventbus.KindMemUpdated, payload)
}

type memHosts struct{ c *core }

func (m memHosts) HostNames(context.Context) []string { return m.c.hosts.auth.Names() }

func (m memHosts) Connected(name string) (connected, known bool) {
	st, ok := m.c.hosts.link.StatusOf(name)
	return st.Connected, ok
}

type judgeKeys struct{ c *core }

func (k judgeKeys) ReadKey(ctx context.Context, path string) (string, error) {
	if k.c.rt.Mode != ports.ModeLive {
		return "", k.c.deny.refuse("judge 讀金鑰檔")
	}
	return keyfile.Store{Files: k.c.rt.LocalFS, Config: k.c.rt.ConfigReader}.ReadKey(ctx, path)
}

func (c *core) scheduleClaimCheck(ctx context.Context, ask judge.ClaimAsk) {
	snap, err := c.rt.ConfigReader.Snapshot(ctx)
	if err != nil {
		slog.Warn("judge claim check skipped: config unreadable", "error", err)
		return
	}
	if fence := c.claimFence(ctx, ask.Caller); fence != nil {
		ask.Fence = fence
	}
	cfg := judge.Config{Enabled: snap.Judge.Enabled, Projects: snap.Judge.Projects, MaxPerHour: int64(snap.Judge.MaxPerHour), Model: snap.Judge.Model}
	judge.NewCollisionSpawner(c.pending.judge, c.rt.BgTasks, func(context.Context) judge.Config { return cfg }).
		ScheduleClaim(ctx, askDeps{c: c, host: c.pending.jev.host, keyFile: snap.Judge.KeyFile}, ask)
}

func (c *core) claimFence(ctx context.Context, bot string) *claimFence {
	var host string
	err := c.store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	if err != nil {
		return nil
	}
	fence, err := c.hosts.auth.Fence(ctx, host)
	if err != nil || fence == nil {
		return nil
	}
	return &claimFence{Fence: hostwire.FenceOf(c.hosts.auth, *fence), c: c}
}

type claimFence struct {
	hostwire.Fence
	c *core
}

func (f *claimFence) IsCurrentNow() bool {
	ok, err := f.c.hosts.auth.IsCurrent(context.Background(), f.Port())
	return err == nil && ok
}

func (f *claimFence) RunCurrent(ctx context.Context, fn func(context.Context) error) (bool, error) {
	return f.c.hosts.auth.RunIfCurrent(ctx, f.Port(), fn)
}

type memPanes struct{ c *core }

func upstreamText(message string) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: message}
}

func (p memPanes) ReadPane(ctx context.Context, host, paneID, socket string, lines uint32) (miscwrites.PaneText, error) {
	if socket != "" {
		return p.readSocket(ctx, host, paneID, socket, lines)
	}
	session, ok := p.c.hosts.sessions.SessionForHost(host)
	fence, err := p.c.hosts.auth.Fence(ctx, host)
	switch {
	case err != nil:
		return miscwrites.PaneText{}, upstreamText(err.Error())
	case fence == nil:
		return miscwrites.PaneText{}, &ports.LcError{Kind: ports.LcNotFound, Message: "host"}
	case !ok:
		return miscwrites.PaneText{}, upstreamText("host `" + host + "` has no Herdr session configured")
	case !p.c.hosts.sessions.SessionConnected(host, session):
		return miscwrites.PaneText{}, upstreamText("host `" + host + "` is not connected")
	}
	read, err := p.c.rt.HerdrPort.PaneRead(ctx, *fence, session, paneID, ports.PaneReadVisible, lines)
	if err != nil {
		return miscwrites.PaneText{}, paneReadErr(err, host, session)
	}
	out := miscwrites.PaneText{HerdrPaneRead: read}
	if size, ok, err := p.c.rt.HerdrPort.PaneSize(ctx, *fence, session, paneID); err == nil && ok {
		out.Cols, out.Rows = &size.Cols, &size.Rows
	}
	return out, nil
}

func paneReadErr(err error, host, session string) error {
	var missing *ports.PortError
	if errors.As(err, &missing) && missing.Kind == ports.PortUnavailable {
		return upstreamText("Herdr session `" + session + "` for host `" + host + "` is not configured")
	}
	return upstreamText(err.Error())
}

func (p memPanes) readSocket(ctx context.Context, host, paneID, socket string, lines uint32) (miscwrites.PaneText, error) {
	if host != hosts.LocalHost {
		return miscwrites.PaneText{}, &ports.LcError{Kind: ports.LcBad, Message: "遠端主機只能讀它設定的那個 herdr session"}
	}
	if p.c.rt.Mode != ports.ModeLive {
		return miscwrites.PaneText{}, upstreamText(p.c.deny.refuse("讀 herdr socket").Error())
	}
	if _, err := p.c.rt.LocalFS.Stat(ctx, socket); err != nil {
		return miscwrites.PaneText{}, upstreamText("herdr socket `" + socket + "` 不在了")
	}
	client := herdr.NewClient(socket)
	read, err := client.PaneRead(paneID, string(ports.PaneReadVisible), lines)
	if err != nil {
		return miscwrites.PaneText{}, upstreamText(err.Error())
	}
	out := miscwrites.PaneText{HerdrPaneRead: ports.HerdrPaneRead{Text: read.Text, Source: read.Source, Revision: read.Revision, Truncated: read.Truncated}}
	if size, ok, err := client.PaneSize(paneID); err == nil && ok {
		out.Cols, out.Rows = &size.Width, &size.Height
	}
	return out, nil
}

type noBulkRestart struct{}

func (noBulkRestart) SpawnScopedFenced(context.Context, reconcile.Scope, ports.HostFence) (map[string]any, error) {
	return nil, errors.New("misc-writes: this runner only reads versions")
}

func (c *core) stopHook() (*miscwrites.StopHook, error) {
	versions, err := cliupdate.NewReal(c.rt.HostExec, c.hosts.auth, func(host string) bool {
		st, ok := c.hosts.link.StatusOf(host)
		return ok && st.Connected
	}, noBulkRestart{})
	if err != nil {
		return nil, err
	}
	base := c.lcRun.run.Base
	port := stopHookPort{c: c, base: base, versions: versions}
	return &miscwrites.StopHook{Files: port, Hosts: port, DataDir: base.DataDir, Instance: base.Instance}, nil
}

type stopHookPort struct {
	c        *core
	base     *runwire.Base
	versions *cliupdate.Real
}

var (
	_ miscwrites.StopHookFiles = stopHookPort{}
	_ miscwrites.StopHookHosts = stopHookPort{}
)

func (p stopHookPort) StopHookConfig() (bool, []string, error) {
	cfg, err := p.c.hosts.cfg.Get()
	if err != nil {
		return false, nil, err
	}
	names := []string{hosts.LocalHost}
	for _, h := range cfg.Hosts {
		names = append(names, h.Name)
	}
	return cfg.Codex.StopHook, names, nil
}

func (p stopHookPort) CodexIdentities(_ context.Context, host string) ([]tools.Identity, error) {
	cfg, err := p.c.hosts.cfg.Get()
	if err != nil {
		return nil, err
	}
	snap, known := p.c.hosts.tools.Snapshot(host)
	return slices.DeleteFunc(tools.IdentitiesForHost(cfg.Identities, host, snap.ShellIdentities, known), func(id tools.Identity) bool {
		return id.Kind != "codex"
	}), nil
}

func (p stopHookPort) fence(ctx context.Context, host string) (ports.HostFence, error) {
	fence, err := p.c.hosts.auth.Fence(ctx, host)
	if err != nil {
		return ports.HostFence{}, err
	}
	if fence == nil {
		return ports.HostFence{}, &ports.LcError{Kind: ports.LcNotFound, Message: "host `" + host + "`"}
	}
	return *fence, nil
}

func (p stopHookPort) HomeOf(ctx context.Context, host string) (string, error) {
	if host == hosts.LocalHost {
		home := pendingIdentities{p.c}.LocalHome()
		if home == "" {
			return "", upstreamText("local home unavailable")
		}
		return home, nil
	}
	fence, err := p.fence(ctx, host)
	if err != nil {
		return "", err
	}
	return p.c.hosts.auth.Home(ctx, fence)
}

func (p stopHookPort) CodexVersion(ctx context.Context, host string) (string, error) {
	fence, err := p.fence(ctx, host)
	if err != nil {
		return "", err
	}
	return p.versions.Version(ctx, host, "codex", fence)
}

func (p stopHookPort) StopStatus(ctx context.Context, t miscwrites.StopTarget) (string, error) {
	if t.Host == hosts.LocalHost {
		status, err := p.base.Codex().StopHookStatus(ctx, t.CodexHome, t.Command)
		return string(status), err
	}
	fence, err := p.fence(ctx, t.Host)
	if err != nil {
		return "", err
	}
	status, err := p.base.RemoteCodex(fence).StopHookStatus(ctx, t.CodexHome, t.Command)
	return string(status), err
}

func (p stopHookPort) GuardStatus(ctx context.Context, t miscwrites.StopTarget, version string) (miscwrites.GuardState, error) {
	policy := codexhook.FailurePolicyFromVersion(version)
	var status codexhook.GuardStatus
	var err error
	if t.Host == hosts.LocalHost {
		status, err = p.base.Codex().GuardStatus(ctx, t.CodexHome, policy)
	} else {
		var fence ports.HostFence
		if fence, err = p.fence(ctx, t.Host); err == nil {
			status, err = p.base.RemoteCodex(fence).GuardStatus(ctx, t.CodexHome, t.KillGuardSH, policy)
		}
	}
	return miscwrites.GuardState{Status: codexhook.StatusLabel(status.Trust), PolicyChangeAvailable: status.PolicyChangeAvailable}, err
}

func (stopHookPort) RecordGuard(host, codexHome, status string) {
	clihooks.RecordGuard(host, codexHome, status)
}

func (p stopHookPort) InstallAndTrust(ctx context.Context, t miscwrites.StopTarget, version string) error {
	policy := codexhook.FailurePolicyFromVersion(version)
	if t.Host == hosts.LocalHost {
		return p.base.Codex().InstallAndTrustLocal(ctx, t.CodexHome, policy)
	}
	fence, err := p.fence(ctx, t.Host)
	if err != nil {
		return err
	}
	return p.base.RemoteCodex(fence).InstallAndTrust(ctx, t.CodexHome, t.RemoteRoot, policy)
}

func (p stopHookPort) LockHome(ctx context.Context, host, codexHome string) (func(), error) {
	return p.base.Codex().LockHome(ctx, host, codexHome)
}
