package quota

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
)

const (
	RemoteLogoutScript = "f=\"$HOME/.gemini/antigravity-cli/antigravity-oauth-token\"; r=0; " +
		"if [ -e \"$f\" ] || [ -L \"$f\" ]; then rm -f \"$f\" && r=1 || { echo AM_FAILED; exit 0; }; fi; " +
		"if command -v security >/dev/null 2>&1 && security find-generic-password -s gemini -a antigravity >/dev/null 2>&1; then " +
		"security delete-generic-password -s gemini -a antigravity >/dev/null 2>&1 && r=1 || { echo AM_FAILED; exit 0; }; fi; " +
		"[ $r = 1 ] && echo AM_REMOVED || echo AM_ABSENT"
	localKeychainDeleteScript = "security delete-generic-password -s gemini -a antigravity >/dev/null 2>&1"
)

var (
	ErrAgyLogoutUnknownHost = errors.New("agy logout: unknown host")
	ErrAgyLogoutSuperseded  = errors.New("agy logout: host superseded")
)

type AgyLogout struct {
	Deps  AgyDeps
	Token *AgyTokenProbe
	Emit  func(ctx context.Context, kind string, payload map[string]any)
}

func (l AgyLogout) fence(ctx context.Context, host string) (ports.HostFence, error) {
	f, err := l.Deps.Fence(ctx, host)
	if err != nil {
		return ports.HostFence{}, err
	}
	if f == nil {
		return ports.HostFence{}, ErrAgyLogoutUnknownHost
	}
	return *f, nil
}

func (l AgyLogout) deleteLocalKeychain(ctx context.Context, fence ports.HostFence) bool {
	res, err := l.Token.Exec.Exec(ports.WithExecBudget(ctx, tokenPresentTimeout), fence, localKeychainDeleteScript, nil)
	return err == nil && res.ExitCode == 0
}

func (l AgyLogout) removeLocal(ctx context.Context, fence ports.HostFence) (bool, error) {
	home, ok := l.Token.Hosts.LocalHome()
	if !ok {
		return false, errors.New("no home directory")
	}
	removed := true
	if err := l.Token.Files.Remove(ctx, filepath.Join(home, quotaagy.TokenFile)); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			var pe *fs.PathError
			if errors.As(err, &pe) {
				err = pe.Err
			}
			return false, fmt.Errorf("cannot remove the agy credentials: %w", err)
		}
		removed = false
	}
	if l.Token.localKeychain(ctx, fence) {
		if !l.deleteLocalKeychain(ctx, fence) {
			return false, errors.New("cannot remove the agy credentials from the Keychain")
		}
		removed = true
	}
	return removed, nil
}

func (l AgyLogout) removeRemote(ctx context.Context, host string, fence ports.HostFence) (bool, error) {
	if !l.Token.Hosts.Connected(ctx, fence) {
		return false, fmt.Errorf("host `%s` is not connected", host)
	}
	res, err := l.Token.Exec.Exec(ports.WithExecBudget(ctx, quotaagy.ProbeTimeout), fence, RemoteLogoutScript, nil)
	if err != nil {
		return false, err
	}
	switch out := strings.TrimSpace(res.Stdout); out {
	case "AM_REMOVED":
		return true, nil
	case "AM_ABSENT":
		return false, nil
	default:
		return false, fmt.Errorf("remote agy logout did not confirm: %s", out)
	}
}

func (l AgyLogout) Logout(ctx context.Context, host string) (bool, error) {
	ctx = context.WithoutCancel(ctx)
	requested, err := l.fence(ctx, host)
	if err != nil {
		return false, err
	}
	defer l.Deps.Locks.Lock(host + kickProbeLockTail)()
	fence, err := l.fence(ctx, host)
	if err != nil {
		return false, err
	}
	if !fence.SameAuthority(requested) {
		return false, ErrAgyLogoutSuperseded
	}
	key := qm.QuotaKey(host, kickKind)
	var removed, had, changed bool
	ran, err := l.Deps.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		var err error
		if fence.HostID == hosts.LocalHost {
			removed, err = l.removeLocal(ctx, fence)
		} else {
			removed, err = l.removeRemote(ctx, host, fence)
		}
		if err != nil {
			return err
		}
		_, had = l.Deps.Store.Get(key)
		l.Deps.Store.Forget(key)
		changed = l.Deps.SetLoggedInQuiet(ctx, host, fence, false)
		return nil
	})
	if err != nil {
		return false, err
	}
	if !ran {
		return false, ErrAgyLogoutSuperseded
	}
	if had {
		l.Emit(ctx, "quota_updated", map[string]any{"kind": key, "host": host, "quota": nil})
	}
	if changed {
		l.Deps.EmitHostChanged(ctx, fence)
	}
	slog.Info("agy logged out: credentials removed and quota snapshots cleared", "host", host, "removed", removed)
	return removed, nil
}
