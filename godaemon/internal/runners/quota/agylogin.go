package quota

import (
	"context"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
)

const (
	AgyLoginWatcherLoopName   = "agy-login-watcher"
	AgyIdentityPollerLoopName = "agy-identity-poller"
	LoginWatch                = 20 * time.Second
	tokenPresentTimeout       = 10 * time.Second
	RemotePresentScript       = "if [ -s \"$HOME/.gemini/antigravity-cli/antigravity-oauth-token\" ] || { command -v security >/dev/null 2>&1 && security find-generic-password -s gemini -a antigravity >/dev/null 2>&1; }; then echo AM_YES; else echo AM_NO; fi"
	localKeychainScript       = "security find-generic-password -s gemini -a antigravity >/dev/null 2>&1"
)

type AgyToolState interface {
	AgyState(ctx context.Context, host string) (installed bool, loggedIn *bool, ok bool)
}

type AgyRefresh interface {
	AuthDeniedActive(key string, fence ports.HostFence) bool
	QuotaPresent(key string) bool
	RefreshGated(ctx context.Context, host string) error
	RefreshIfDue(ctx context.Context, host string) error
}

type TokenHosts interface {
	Connected(ctx context.Context, fence ports.HostFence) bool
	LocalHome() (string, bool)
}

type AgyTokenProbe struct {
	Exec  ports.HostExecPort
	Files ports.LocalFS
	Hosts TokenHosts
	GOOS  string
}

func NewAgyTokenProbe(exec ports.HostExecPort, files ports.LocalFS, hostsInfo TokenHosts) *AgyTokenProbe {
	return &AgyTokenProbe{Exec: exec, Files: files, Hosts: hostsInfo, GOOS: runtime.GOOS}
}

func (t *AgyTokenProbe) localKeychain(ctx context.Context, fence ports.HostFence) bool {
	if t.GOOS != "darwin" {
		return false
	}
	res, err := t.Exec.Exec(ports.WithExecBudget(ctx, tokenPresentTimeout), fence, localKeychainScript, nil)
	return err == nil && res.ExitCode == 0
}

func (t *AgyTokenProbe) TokenPresent(ctx context.Context, fence ports.HostFence) *bool {
	yes, no := true, false
	if fence.HostID == hosts.LocalHost {
		home, ok := t.Hosts.LocalHome()
		if !ok {
			return nil
		}
		if st, err := t.Files.Stat(ctx, filepath.Join(home, quotaagy.TokenFile)); err == nil && st.Size() > 0 {
			return &yes
		}
		if t.localKeychain(ctx, fence) {
			return &yes
		}
		return &no
	}
	if !t.Hosts.Connected(ctx, fence) {
		return nil
	}
	res, err := t.Exec.Exec(ports.WithExecBudget(ctx, tokenPresentTimeout), fence, RemotePresentScript, nil)
	if err != nil {
		return nil
	}
	switch strings.TrimSpace(res.Stdout) {
	case "AM_YES":
		return &yes
	case "AM_NO":
		return &no
	}
	return nil
}

type TokenPresence interface {
	TokenPresent(ctx context.Context, fence ports.HostFence) *bool
}

type AgyLoginWatcher struct {
	Tools   AgyToolState
	Fences  HostFences
	Refresh AgyRefresh
	Token   TokenPresence
	Hosts   PollableHostList
	Clock   ports.Clock
}

func NewAgyLoginWatcher(tools AgyToolState, fences HostFences, refresh AgyRefresh, token TokenPresence, hostList PollableHostList, clock ports.Clock) *AgyLoginWatcher {
	return &AgyLoginWatcher{Tools: tools, Fences: fences, Refresh: refresh, Token: token, Hosts: hostList, Clock: clock}
}

func (w *AgyLoginWatcher) Once(ctx context.Context, host string) {
	installed, loggedIn, ok := w.Tools.AgyState(ctx, host)
	if !ok || !installed || loggedIn == nil {
		return
	}
	fence, err := w.Fences.Fence(ctx, host)
	if err != nil || fence == nil {
		return
	}
	key := qm.QuotaKey(host, kickKind)
	var probeErr error
	switch {
	case !*loggedIn:
		if w.Refresh.AuthDeniedActive(key, *fence) {
			return
		}
		if p := w.Token.TokenPresent(ctx, *fence); p == nil || !*p {
			return
		}
		probeErr = w.Refresh.RefreshGated(ctx, host)
	case w.Refresh.QuotaPresent(key):
		return
	default:
		probeErr = w.Refresh.RefreshIfDue(ctx, host)
	}
	if probeErr != nil {
		slog.Warn("agy quota probe after login failed", "host", host, "error", probeErr)
	}
}

func (w *AgyLoginWatcher) Run(ctx context.Context) {
	runPeriodic(ctx, w.Clock, LoginWatch, LoginWatch, func(ctx context.Context) {
		for _, host := range w.Hosts.PollableHosts(ctx) {
			w.Once(ctx, host)
		}
	})
}

type AgyIdentityRecheckDeps interface {
	IdentitiesForHost(ctx context.Context, host string) []qm.IdentityCfg
	RecheckIdentityLogin(ctx context.Context, host, name string)
}

type AgyIdentityPoller struct {
	Deps  AgyIdentityRecheckDeps
	Hosts PollableHostList
	Clock ports.Clock
}

func NewAgyIdentityPoller(deps AgyIdentityRecheckDeps, hostList PollableHostList, clock ports.Clock) *AgyIdentityPoller {
	return &AgyIdentityPoller{Deps: deps, Hosts: hostList, Clock: clock}
}

func (p *AgyIdentityPoller) Once(ctx context.Context) {
	for _, host := range p.Hosts.PollableHosts(ctx) {
		var named []Identity
		for _, i := range p.Deps.IdentitiesForHost(ctx, host) {
			if !qm.IdentitySharesDefault(i.Kind, i.Env) {
				named = append(named, Identity{i.Name, i.Kind})
			}
		}
		for _, name := range AgyIdentityNames(named) {
			p.Deps.RecheckIdentityLogin(ctx, host, name)
		}
	}
}

func (p *AgyIdentityPoller) Run(ctx context.Context) {
	runPeriodic(ctx, p.Clock, AgyIdentityRecheck, AgyIdentityRecheck, p.Once)
}
