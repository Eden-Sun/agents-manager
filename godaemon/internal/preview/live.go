package preview

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const remoteShellWait = 10 * time.Second

type ShellExec interface {
	Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error)
}

type ShellHosts interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Connected(host string) bool
	RemotePath(host string) string
}

type HostShell struct {
	Exec  ShellExec
	Hosts ShellHosts
	Host  string
}

func (s HostShell) Run(ctx context.Context, script string) (string, bool) {
	if s.Exec == nil || s.Hosts == nil || s.Host == hosts.LocalHost || !s.Hosts.Connected(s.Host) {
		return "", false
	}
	fence, err := s.Hosts.CurrentFence(ctx, ports.HostID(s.Host))
	if err != nil || fence == nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, remoteShellWait)
	defer cancel()
	res, err := s.Exec.Exec(ctx, *fence, hosts.RemotePathPrefix(s.Hosts.RemotePath(s.Host))+script, nil)
	if err != nil || res.ExitCode != 0 || res.StdoutTruncated {
		slog.Debug("preview: remote query failed", "host", s.Host, "error", err, "exit", res.ExitCode)
		return "", false
	}
	return res.Stdout, true
}

type LocalShell struct {
	Exec  ShellExec
	Hosts ShellHosts
}

func (s LocalShell) Run(ctx context.Context, script string) (string, bool) {
	if s.Exec == nil || s.Hosts == nil {
		return "", false
	}
	fence, err := s.Hosts.CurrentFence(ctx, hosts.LocalHost)
	if err != nil || fence == nil {
		return "", false
	}
	res, err := s.Exec.Exec(ctx, *fence, script, nil)
	if err != nil || res.ExitCode != 0 || res.StdoutTruncated {
		return "", false
	}
	return res.Stdout, true
}

type Sessions interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	SessionForBot(ctx context.Context, bot ports.BotID, host ports.HostID) (*ports.SessionID, error)
	SessionForRun(ctx context.Context, run ports.RunID) (*ports.SessionID, error)
	IsConnected(ctx context.Context, fence ports.HostFence, session ports.SessionID) (bool, error)
}

type LiveEnvs struct {
	Herdr        LocalHerdr
	Sessions     Sessions
	Probe        LocalProbe
	Exec         ShellExec
	Hosts        ShellHosts
	Management   ports.SessionID
	SnapshotOnly bool
}

func (l LiveEnvs) local(fence ports.HostFence, session ports.SessionID) Env {
	return LocalEnv{Herdr: l.Herdr, Fence: fence, Session: session, Probe: l.Probe, Shell: LocalShell{Exec: l.Exec, Hosts: l.Hosts}, OwnPID: int32(os.Getpid()), snapshotOnly: l.SnapshotOnly}
}

func (l LiveEnvs) connected(ctx context.Context, session *ports.SessionID) (ports.HostFence, bool) {
	if l.Herdr == nil || l.Sessions == nil || session == nil || *session == "" {
		return ports.HostFence{}, false
	}
	fence, err := l.Sessions.CurrentFence(ctx, hosts.LocalHost)
	if err != nil || fence == nil {
		return ports.HostFence{}, false
	}
	up, err := l.Sessions.IsConnected(ctx, *fence, *session)
	return *fence, err == nil && up
}

func (l LiveEnvs) ForRun(ctx context.Context, run db.Run) (Env, error) {
	unavailable := &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprintf("no Herdr session is available for run `%s`", run.ID)}
	if l.Sessions == nil {
		return nil, unavailable
	}
	session, err := l.Sessions.SessionForRun(ctx, ports.RunID(run.ID))
	if err != nil {
		return nil, unavailable
	}
	fence, ok := l.connected(ctx, session)
	if !ok {
		return nil, unavailable
	}
	return l.local(fence, *session), nil
}

func (l LiveEnvs) Fallback() Env {
	var fence ports.HostFence
	if l.Sessions != nil {
		if f, err := l.Sessions.CurrentFence(context.Background(), hosts.LocalHost); err == nil && f != nil {
			fence = *f
		}
	}
	return l.local(fence, l.Management)
}

func (l LiveEnvs) ForBot(ctx context.Context, botID string) (Env, bool) {
	if l.Sessions == nil {
		return nil, false
	}
	session, err := l.Sessions.SessionForBot(ctx, ports.BotID(botID), hosts.LocalHost)
	if err != nil {
		return nil, false
	}
	fence, ok := l.connected(ctx, session)
	if !ok {
		return nil, false
	}
	return l.local(fence, *session), true
}

func (l LiveEnvs) Remote(host string) Env {
	return RemoteEnv{Shell: HostShell{Exec: l.Exec, Hosts: l.Hosts, Host: host}}
}

type LanSwitch interface {
	Enabled() bool
}

type LiveSettings struct {
	Access LanSwitch
	Cfg    func(ctx context.Context) PreviewCfg
}

func (s LiveSettings) AllowLAN() bool { return s.Access != nil && s.Access.Enabled() }

func (s LiveSettings) Preview(ctx context.Context) PreviewCfg {
	if s.Cfg == nil {
		return PreviewCfg{}
	}
	return s.Cfg(ctx)
}

type EventEmitter interface {
	Emit(ctx context.Context, event ports.EventEnvelope) (ports.EventSeq, error)
}

type LiveEvents struct{ Sink EventEmitter }

func (e LiveEvents) Emit(ctx context.Context, kind string, data map[string]any) {
	if e.Sink == nil {
		return
	}
	if data == nil {
		data = map[string]any{}
	}
	payload, err := serdejson.MarshalString(data)
	if err != nil {
		slog.Warn("preview event could not be encoded", "kind", kind, "error", err)
		return
	}
	if _, err := e.Sink.Emit(context.WithoutCancel(ctx), ports.EventEnvelope{Kind: kind, PayloadJSON: payload}); err != nil {
		slog.Warn("preview event was not published", "kind", kind, "error", err)
	}
}
