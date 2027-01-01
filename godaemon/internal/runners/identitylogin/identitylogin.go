package identitylogin

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"runtime"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/loginassist"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	msgNoLoginCLI         = "CLI 不在 PATH，無法登入"
	msgNoLogoutCLI        = "CLI 不在 PATH，無法登出"
	msgLogoutKinds        = "kind must be one of claude | codex | grok | agy | muse"
	msgWindowsAgyIdentity = "Windows 尚不支援獨立 agy 帳號的登入與登出（避免覆蓋預設帳號，請直接用預設 agy 帳號）"
	defaultClaude         = "cc0"
	claudeKind            = "claude"
	agyKind               = "agy"
	museKind              = "muse"
)

var ErrNotReady = errors.New("identitylogin: dependencies are not wired")

type Fences interface {
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error)
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
}

type Hosts interface {
	Fences
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

type Shells interface {
	Open(ctx context.Context, host string, cwd *string) (hostshell.Shell, error)
	SendText(ctx context.Context, host, paneID, text string, enter bool) error
	Close(ctx context.Context, host, paneID string) error
}

type Clients interface {
	ClientFor(ctx context.Context, host string) (ports.HostFence, ports.SessionID, error)
}

type Herdr interface {
	PaneProcessInfo(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) ([]ports.HerdrProcessInfo, error)
}

type Assist interface {
	PruneDead(host, identity string)
	Reserve(host, identity string) (*loginassist.Reservation, error)
	AgyAssistTick(ctx context.Context, host, paneID string, loggedIn bool)
}

type Rechecker interface {
	Recheck(ctx context.Context, host, identity string, fence ports.HostFence) *bool
}

type Prompts interface {
	ClearAndPush(ctx context.Context, host, identity string)
}

type MuseShadow interface {
	EnsureShadow(ctx context.Context, fence ports.HostFence, env map[string]string, home string) error
}

type Deps struct {
	Hosts       Hosts
	Shells      Shells
	Clients     Clients
	Herdr       Herdr
	Assist      Assist
	Tools       tools.Deps
	Recheck     Rechecker
	Prompts     Prompts
	HostChanged func(ctx context.Context, fence ports.HostFence)
	Detect      func(host string)
	Muse        MuseShadow
	Lifetime    context.Context
	Now         func() time.Time
	Sleep       func(ctx context.Context, d time.Duration) bool
	Stat        func(name string) (fs.FileInfo, error)
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	if d.Hosts == nil || d.Shells == nil || d.Clients == nil || d.Herdr == nil || d.Assist == nil || d.Recheck == nil || d.Prompts == nil ||
		d.HostChanged == nil || d.Detect == nil || d.Lifetime == nil ||
		d.Tools.Exec == nil || d.Tools.Auth == nil || d.Tools.Config == nil || d.Tools.Cache == nil || d.Tools.Now == nil {
		return nil, ErrNotReady
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Sleep == nil {
		d.Sleep = SleepFor
	}
	if d.Stat == nil {
		d.Stat = os.Stat
	}
	return &Service{d: d}, nil
}

func SleepFor(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func Upstream(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func Bad(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBad, Message: message}
}

func NotFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func HostFence(ctx context.Context, hosts Fences, host string) (ports.HostFence, error) {
	fence, err := hosts.Fence(ctx, host)
	if err != nil {
		return ports.HostFence{}, Upstream(err)
	}
	if fence == nil {
		return ports.HostFence{}, NotFound("host")
	}
	return *fence, nil
}

func OpenAndRun(ctx context.Context, hosts Fences, shells Shells, fence ports.HostFence, host, command, changed string, opened func(hostshell.Shell)) (hostshell.Shell, error) {
	var out hostshell.Shell
	ran, err := hosts.RunIfCurrent(context.WithoutCancel(ctx), fence, func(ctx context.Context) error {
		shell, err := shells.Open(ctx, host, nil)
		if err != nil {
			return err
		}
		if err := shells.SendText(ctx, host, shell.PaneID, command, true); err != nil {
			_ = shells.Close(ctx, host, shell.PaneID)
			return err
		}
		if opened != nil {
			opened(shell)
		}
		out = shell
		return nil
	})
	if err != nil {
		return hostshell.Shell{}, err
	}
	if !ran {
		return hostshell.Shell{}, Upstream(fmt.Errorf("host `%s` changed before %s started", host, changed))
	}
	return out, nil
}

func assisted(kind string) bool {
	switch kind {
	case claudeKind, "codex", agyKind, museKind:
		return true
	}
	return false
}

func (s *Service) prepareShadow(ctx context.Context, host string, idn tools.Identity, fence ports.HostFence, home string) {
	switch idn.Kind {
	case agyKind:
		if err := tools.EnsureAgyShadowHome(ctx, s.d.Tools.Exec, fence, idn.Env, home); err != nil {
			slog.Warn("agy shadow HOME could not be prepared", "host", host, "identity", idn.Name, "error", err)
		}
	case museKind:
		err := errors.New("muse shadow is not wired")
		if s.d.Muse != nil {
			err = s.d.Muse.EnsureShadow(ctx, fence, idn.Env, home)
		}
		if err != nil {
			slog.Warn("muse shadow XDG dirs could not be prepared", "host", host, "identity", idn.Name, "error", err)
		}
	}
}

var localPowerShell = runtime.GOOS == "windows"

func (s *Service) command(host, kind, binPath string, env map[string]string, logout bool) (string, error) {
	powershell := localPowerShell && host == tools.LocalHost
	if logout {
		if c, ok := tools.IdentityLogoutCommandAt(kind, binPath, env, powershell); ok {
			return c, nil
		}
		return "", Bad(fmt.Sprintf("kind %s 沒有登出指令", kind))
	}
	if c, ok := tools.IdentityLoginCommandAt(kind, binPath, env, powershell); ok {
		return c, nil
	}
	return "", Bad(fmt.Sprintf("kind %s 沒有登入指令", kind))
}

func (s *Service) Auth(ctx context.Context, host, identity string, logout bool) (hostshell.Shell, error) {
	fence, err := HostFence(ctx, s.d.Hosts, host)
	if err != nil {
		return hostshell.Shell{}, err
	}
	idn, ok := s.d.Tools.IdentityForHost(ctx, host, identity)
	if !ok {
		if identity != defaultClaude || logout {
			return hostshell.Shell{}, NotFound("identity")
		}
		idn = tools.Identity{Name: defaultClaude, Kind: claudeKind, Env: map[string]string{}}
	}
	if _, hasHome := tools.AgyIdentityHome(idn.Env); localPowerShell && host == tools.LocalHost && idn.Kind == agyKind && hasHome {
		return hostshell.Shell{}, &ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{
			"error":   "unsupported_on_windows",
			"reason":  "unsupported_on_windows",
			"feature": "separate agy account",
			"message": msgWindowsAgyIdentity,
		}}
	}
	toolPath, ok := s.d.Tools.Cache.ToolPath(host, idn.Kind)
	if !ok {
		return hostshell.Shell{}, ports.NewLcConflict("identity_login_unavailable", map[string]any{
			"host": host, "identity": identity, "kind": idn.Kind, "message": msgNoLoginCLI,
		})
	}
	home, err := s.d.Hosts.Home(ctx, fence)
	if err != nil {
		return hostshell.Shell{}, Upstream(err)
	}
	env := make(map[string]string, len(idn.Env))
	for k, v := range idn.Env {
		if tools.ValidEnvName(k) {
			env[k] = config.ExpandHome(v, home)
		}
	}
	s.prepareShadow(ctx, host, idn, fence, home)
	command, err := s.command(host, idn.Kind, toolPath, env, logout)
	if err != nil {
		return hostshell.Shell{}, err
	}
	var opened func(hostshell.Shell)
	if !logout && assisted(idn.Kind) {
		s.d.Assist.PruneDead(host, identity)
		reservation, err := s.d.Assist.Reserve(host, identity)
		if err != nil {
			return hostshell.Shell{}, err
		}
		defer reservation.Release()
		opened = func(shell hostshell.Shell) { reservation.Register(shell.PaneID, shell.CreatedAt, idn.Kind) }
	}
	startedAt := s.d.Now()
	shell, err := OpenAndRun(ctx, s.d.Hosts, s.d.Shells, fence, host, command, "identity authentication", opened)
	if err != nil {
		return hostshell.Shell{}, err
	}
	go func() {
		defer gosafe.Recover("identitylogin.Service.Auth")
		s.watch(watched{
			host:      host,
			identity:  identity,
			kind:      idn.Kind,
			shell:     shell,
			logout:    logout,
			fence:     fence,
			credFile:  credentialFilePath(idn.Kind, env, home),
			startedAt: startedAt,
		})
	}()
	return shell, nil
}

func (s *Service) Recheck(ctx context.Context, host, identity string) *bool {
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil || fence == nil {
		return nil
	}
	return s.d.Recheck.Recheck(ctx, host, identity, *fence)
}

func (s *Service) LogoutKind(ctx context.Context, host, kind string) (hostshell.Shell, error) {
	switch kind {
	case claudeKind, "codex", "grok", museKind:
	default:
		return hostshell.Shell{}, Bad(msgLogoutKinds)
	}
	fence, err := HostFence(ctx, s.d.Hosts, host)
	if err != nil {
		return hostshell.Shell{}, err
	}
	toolPath, ok := s.d.Tools.Cache.ToolPath(host, kind)
	if !ok {
		return hostshell.Shell{}, ports.NewLcConflict("identity_login_unavailable", map[string]any{
			"host": host, "kind": kind, "message": msgNoLogoutCLI,
		})
	}
	command, err := s.command(host, kind, toolPath, nil, true)
	if err != nil {
		return hostshell.Shell{}, err
	}
	shell, err := OpenAndRun(ctx, s.d.Hosts, s.d.Shells, fence, host, command, "logout", nil)
	if err != nil {
		return hostshell.Shell{}, err
	}
	go func() {
		defer gosafe.Recover("identitylogin.Service.LogoutKind")
		s.watch(watched{host: host, kind: kind, shell: shell, logout: true, fence: fence})
	}()
	go func() {
		defer gosafe.Recover("identitylogin.Service.LogoutKind")
		s.detectWhenGone(host, shell.PaneID)
	}()
	return shell, nil
}
