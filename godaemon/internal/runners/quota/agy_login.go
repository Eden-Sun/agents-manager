package quota

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const (
	AgyLoginWatch   = 20 * time.Second
	AgyTokenFile    = ".gemini/antigravity-cli/antigravity-oauth-token"
	AgyProbeTimeout = 40 * time.Second
)

const AgyRemoteLogoutScript = "f=\"$HOME/.gemini/antigravity-cli/antigravity-oauth-token\"; r=0; " +
	"if [ -e \"$f\" ] || [ -L \"$f\" ]; then rm -f \"$f\" && r=1 || { echo AM_FAILED; exit 0; }; fi; " +
	"if command -v security >/dev/null 2>&1 && security find-generic-password -s gemini -a antigravity >/dev/null 2>&1; then " +
	"security delete-generic-password -s gemini -a antigravity >/dev/null 2>&1 && r=1 || { echo AM_FAILED; exit 0; }; fi; " +
	"[ $r = 1 ] && echo AM_REMOVED || echo AM_ABSENT"

const AgyRemotePresentScript = "if [ -s \"$HOME/.gemini/antigravity-cli/antigravity-oauth-token\" ] || { command -v security >/dev/null 2>&1 && security find-generic-password -s gemini -a antigravity >/dev/null 2>&1; }; then echo AM_YES; else echo AM_NO; fi"

var (
	ErrAgyLogoutUnknownHost = errors.New("unknown host")
	ErrAgyLogoutSuperseded  = errors.New("host superseded")
)

type AgyLogoutFailed struct{ Msg string }

func (e *AgyLogoutFailed) Error() string { return e.Msg }

type AgyLoginDeps[F any] interface {
	AgyRefreshDeps[F]
	AgyDeps[F]
	AuthDeniedActive(key string, fence F) bool
	HasQuota(key string) bool
	IsLocal(fence F) bool
	IsConnected(fence F) bool
	SameAuthority(a, b F) bool
	RunIfCurrent(ctx context.Context, fence F, f func() error) bool
	SSHExec(ctx context.Context, fence F, script string, timeout time.Duration) (string, error)
	LocalHome() (string, bool)
	LocalKeychain(ctx context.Context, op string) bool
	SetLoggedInQuiet(ctx context.Context, host string, fence F, loggedIn bool) bool
	EmitQuotaCleared(ctx context.Context, key, host string)
}

func ParseAgyPresent(out string) *bool {
	var v bool
	switch strings.TrimSpace(out) {
	case "AM_YES":
		v = true
	case "AM_NO":
		v = false
	default:
		return nil
	}
	return &v
}

func AgyTokenPresent[F any](ctx context.Context, d AgyLoginDeps[F], fence F) *bool {
	if d.IsLocal(fence) {
		home, ok := d.LocalHome()
		if !ok {
			return nil
		}
		if st, err := os.Stat(filepath.Join(home, AgyTokenFile)); err == nil && st.Size() > 0 {
			t := true
			return &t
		}
		v := d.LocalKeychain(ctx, "find-generic-password")
		return &v
	}
	if !d.IsConnected(fence) {
		return nil
	}
	out, err := d.SSHExec(ctx, fence, AgyRemotePresentScript, 10*time.Second)
	if err != nil {
		return nil
	}
	return ParseAgyPresent(out)
}

func AgyLoginWatchOnce[F any](ctx context.Context, d AgyLoginDeps[F], host string) {
	installed, loggedIn, ok := d.AgyState(ctx, host)
	if !ok || !installed || loggedIn == nil {
		return
	}
	fence, ok := d.Fence(ctx, host)
	if !ok {
		return
	}
	key := qm.QuotaKey(host, "agy")
	if !*loggedIn {
		if d.AuthDeniedActive(key, fence) {
			return
		}
		if p := AgyTokenPresent(ctx, d, fence); p == nil || !*p {
			return
		}
		_, _ = RefreshAgyGated[F](ctx, d, host)
		return
	}
	if d.HasQuota(key) {
		return
	}
	_, _ = RefreshAgyIfDue[F](ctx, d, host)
}

func RunAgyLoginWatcher(ctx context.Context, hosts PollHosts, once func(ctx context.Context, host string)) {
	for {
		if !sleepOrDone(ctx, AgyLoginWatch) {
			return
		}
		for _, h := range hosts(ctx) {
			once(ctx, h)
		}
	}
}

func AgyLogout[F any](ctx context.Context, d AgyLoginDeps[F], host string) (bool, error) {
	requested, ok := d.Fence(ctx, host)
	if !ok {
		return false, ErrAgyLogoutUnknownHost
	}
	unlock := d.LockProbe(host + "#agy")
	defer unlock()
	fence, ok := d.Fence(ctx, host)
	if !ok {
		return false, ErrAgyLogoutUnknownHost
	}
	if !d.SameAuthority(fence, requested) {
		return false, ErrAgyLogoutSuperseded
	}
	var removed, had, changed bool
	var inner error
	body := func() error {
		if d.IsLocal(fence) {
			home, ok := d.LocalHome()
			if !ok {
				return &AgyLogoutFailed{Msg: "no home directory"}
			}
			file := false
			if err := os.Remove(filepath.Join(home, AgyTokenFile)); err == nil {
				file = true
			} else if !errors.Is(err, os.ErrNotExist) {
				return &AgyLogoutFailed{Msg: fmt.Sprintf("cannot remove the agy credentials: %v", err)}
			}
			keychain := d.LocalKeychain(ctx, "find-generic-password")
			if keychain && !d.LocalKeychain(ctx, "delete-generic-password") {
				return &AgyLogoutFailed{Msg: "cannot remove the agy credentials from the Keychain"}
			}
			removed = file || keychain
		} else {
			if !d.IsConnected(fence) {
				return &AgyLogoutFailed{Msg: fmt.Sprintf("host `%s` is not connected", host)}
			}
			out, err := d.SSHExec(ctx, fence, AgyRemoteLogoutScript, AgyProbeTimeout)
			if err != nil {
				return &AgyLogoutFailed{Msg: err.Error()}
			}
			switch o := strings.TrimSpace(out); o {
			case "AM_REMOVED":
				removed = true
			case "AM_ABSENT":
				removed = false
			default:
				return &AgyLogoutFailed{Msg: fmt.Sprintf("remote agy logout did not confirm: %s", o)}
			}
		}
		key := qm.QuotaKey(host, "agy")
		had = d.HasQuota(key)
		d.Forget(ctx, key)
		changed = d.SetLoggedInQuiet(ctx, host, fence, false)
		return nil
	}
	ran := d.RunIfCurrent(ctx, fence, func() error {
		inner = body()
		return inner
	})
	if !ran {
		return false, ErrAgyLogoutSuperseded
	}
	if inner != nil {
		return false, inner
	}
	if had {
		d.EmitQuotaCleared(ctx, qm.QuotaKey(host, "agy"), host)
	}
	if changed {
		d.EmitHostChanged(ctx, fence)
	}
	return removed, nil
}
