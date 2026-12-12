package preview

import (
	"context"
	"log/slog"
	"math"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	TailLines        = 40
	localConnectWait = 400 * time.Millisecond
	localRepoWait    = 5 * time.Second
	localScanWait    = 10 * time.Second
	cleanupRPCWait   = 15 * time.Second
	cleanupWait      = 5 * cleanupRPCWait
)

type LocalHerdr interface {
	PaneGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (*ports.HerdrPaneInfo, error)
	PaneRead(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error)
	PaneShell(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (ports.HerdrPaneShell, error)
	PaneSendText(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID, text string) error
	PaneSendKeys(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, keys []string) error
	PaneClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) error
	PaneSplit(ctx context.Context, fence ports.HostFence, session ports.SessionID, targetPaneID, direction, cwd string, env map[string]string) (ports.HerdrPaneInfo, error)
	TabList(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID string) ([]ports.HerdrTabInfo, error)
	TabClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, tabID string) (bool, error)
}

type LocalProbe interface {
	Dump(ctx context.Context) (string, bool)
	Listen(ctx context.Context, pids []int32) (string, bool)
	Cwds(ctx context.Context, pids []int32) (string, bool)
	Commands(ctx context.Context) (string, bool)
}

type LocalEnv struct {
	Herdr        LocalHerdr
	Fence        ports.HostFence
	Session      ports.SessionID
	Probe        LocalProbe
	Shell        RemoteShell
	OwnPID       int32
	snapshotOnly bool
}

func (e LocalEnv) Spawn(ctx context.Context, targetPane, cwd, cmd string) (string, error) {
	pane, err := e.Herdr.PaneSplit(ctx, e.Fence, e.Session, targetPane, "down", cwd, map[string]string{})
	if err != nil {
		return "", err
	}
	err = e.Herdr.PaneSendText(ctx, e.Fence, e.Session, pane.ID, cmd)
	if err == nil {
		err = e.Herdr.PaneSendKeys(ctx, e.Fence, e.Session, pane.ID, []string{"enter"})
	}
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupRPCWait)
		defer cancel()
		if closeErr := e.Herdr.PaneClose(cleanup, e.Fence, e.Session, pane.ID); closeErr != nil {
			slog.Warn("preview: cannot close an unfinished pane", "pane", pane.ID, "error", closeErr)
		}
		return "", err
	}
	return pane.ID, nil
}

func (e LocalEnv) PaneAlive(ctx context.Context, paneID string) *bool {
	p, err := e.Herdr.PaneGet(ctx, e.Fence, e.Session, paneID)
	if err != nil {
		return nil
	}
	return boolPtr(p != nil)
}

func (e LocalEnv) PaneTail(ctx context.Context, paneID string) string {
	r, err := e.Herdr.PaneRead(ctx, e.Fence, e.Session, paneID, ports.PaneReadRecent, TailLines)
	if err != nil {
		return ""
	}
	return r.Text
}

func (e LocalEnv) ClosePane(ctx context.Context, paneID string) bool {
	getCtx, cancel := context.WithTimeout(ctx, cleanupRPCWait)
	p, err := e.Herdr.PaneGet(getCtx, e.Fence, e.Session, paneID)
	cancel()
	if err != nil {
		return false
	}
	if p == nil {
		return true
	}
	closeCtx, cancel := context.WithTimeout(ctx, cleanupRPCWait)
	_ = e.Herdr.PaneClose(closeCtx, e.Fence, e.Session, paneID)
	cancel()
	if strings.TrimSpace(p.WorkspaceID) != "" && strings.TrimSpace(p.TabID) != "" {
		e.closeTabIfEmpty(ctx, p.WorkspaceID, p.TabID)
	}
	verifyCtx, cancel := context.WithTimeout(ctx, cleanupRPCWait)
	defer cancel()
	after, err := e.Herdr.PaneGet(verifyCtx, e.Fence, e.Session, paneID)
	return err == nil && after == nil
}

func (e LocalEnv) closeTabIfEmpty(ctx context.Context, workspaceID, tabID string) {
	listCtx, cancel := context.WithTimeout(ctx, cleanupRPCWait)
	tabs, err := e.Herdr.TabList(listCtx, e.Fence, e.Session, workspaceID)
	cancel()
	if err != nil {
		return
	}
	for _, t := range tabs {
		if t.ID != tabID {
			continue
		}
		if t.PaneCount == 0 {
			closeCtx, cancel := context.WithTimeout(ctx, cleanupRPCWait)
			defer cancel()
			_, _ = e.Herdr.TabClose(closeCtx, e.Fence, e.Session, tabID)
		}
		return
	}
}

func dialLoopback(ctx context.Context, port uint16) bool {
	hit := make(chan bool, 2)
	for _, addr := range []string{"127.0.0.1", "::1"} {
		go func() {
			d := net.Dialer{Timeout: localConnectWait}
			c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(addr, strconv.Itoa(int(port))))
			if err == nil {
				_ = c.Close()
			}
			hit <- err == nil
		}()
	}
	a, b := <-hit, <-hit
	return a || b
}

func (e LocalEnv) PortListening(ctx context.Context, port uint16) bool {
	return !e.snapshotOnly && dialLoopback(ctx, port)
}

func (e LocalEnv) PortState(ctx context.Context, port uint16) *bool {
	if e.snapshotOnly {
		return nil
	}
	return boolPtr(e.PortListening(ctx, port))
}

func (e LocalEnv) PortReleased(_ context.Context, port uint16) bool {
	return !e.snapshotOnly && portReleased(port)
}

func (e LocalEnv) ScanServers(ctx context.Context, roots []string) ([]ViteProc, bool) {
	if e.Probe == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, localScanWait)
	defer cancel()
	ps, ok := e.Probe.Commands(ctx)
	if !ok {
		return nil, false
	}
	listen, ok := e.Probe.Listen(ctx, nil)
	if !ok {
		return nil, false
	}
	byPID := ParseLsof(listen)
	if len(byPID) == 0 {
		return []ViteProc{}, true
	}
	pids := make([]int32, 0, len(byPID))
	for pid := range byPID {
		pids = append(pids, pid)
	}
	cwds, ok := e.Probe.Cwds(ctx, pids)
	if !ok {
		return nil, false
	}
	return JoinServers(byPID, ParseLsofCwd(cwds), ParsePSCommands(ps), roots, e.OwnPID), true
}

func (e LocalEnv) PaneListeners(ctx context.Context, paneID string) ([]Listener, bool) {
	if e.Probe == nil {
		return nil, false
	}
	shell, err := e.Herdr.PaneShell(ctx, e.Fence, e.Session, paneID)
	if err != nil || shell.ShellPID == nil || *shell.ShellPID < math.MinInt32 || *shell.ShellPID > math.MaxInt32 {
		return nil, false
	}
	dump, ok := e.Probe.Dump(ctx)
	if !ok {
		return nil, false
	}
	facts, ok := memproc.PaneFactsForShell(dump, paneID, int32(*shell.ShellPID))
	if !ok {
		return nil, false
	}
	if len(facts.PIDs) == 0 {
		return []Listener{}, true
	}
	ctx, cancel := context.WithTimeout(ctx, localScanWait)
	defer cancel()
	out, ok := e.Probe.Listen(ctx, facts.PIDs)
	if !ok {
		return nil, false
	}
	return ParseListeners(out), true
}

func (e LocalEnv) RepoKey(ctx context.Context, dir string) (RepoKey, bool) {
	if e.Shell == nil {
		return RepoKey{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, localRepoWait)
	defer cancel()
	q := hosts.SHQuote(dir)
	common, ok := e.Shell.Run(ctx, "git -C "+q+" rev-parse --git-common-dir 2>/dev/null")
	if !ok {
		return RepoKey{}, false
	}
	origin, ok := e.Shell.Run(ctx, "git -C "+q+" config --get remote.origin.url 2>/dev/null; true")
	if !ok {
		return RepoKey{}, false
	}
	return ParseRepoKey(dir, common, origin)
}
