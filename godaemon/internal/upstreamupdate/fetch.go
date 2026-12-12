package upstreamupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	fetchTimeout   = 20 * time.Second
	VersionTimeout = 20 * time.Second
	userAgent      = "agents-manager"
	fetchBodyCap   = 8 << 20
)

var HTTPRetryDelays = []time.Duration{500 * time.Millisecond, 1000 * time.Millisecond}

type HTTPFetch struct {
	RT     ports.APIHTTPPort
	Delays []time.Duration
}

func retryable(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var op *net.OpError
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &op) && op.Op == "dial")
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (f HTTPFetch) once(ctx context.Context, url string) (int, string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, "", "", err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := f.RT.RoundTrip(req)
	if err != nil {
		return 0, "", "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, fetchBodyCap))
	if err != nil {
		return resp.StatusCode, resp.Status, "", fmt.Errorf("body: %w", err)
	}
	return resp.StatusCode, resp.Status, string(body), nil
}

func (f HTTPFetch) Get(ctx context.Context, url, what string) (string, error) {
	attempt := 0
	for {
		code, status, body, err := f.once(ctx, url)
		if err != nil && strings.HasPrefix(err.Error(), "body: ") {
			return "", fmt.Errorf("讀 %s回應失敗：%v", what, errors.Unwrap(err))
		}
		retry := attempt < len(f.Delays)
		if err == nil && code >= 500 && code <= 599 {
			if !retry {
				return "", fmt.Errorf("抓 %s 失敗：HTTP %s", what, status)
			}
			slog.Warn("抓 "+what+" 回 5xx，準備重試", "url", url, "status", status, "attempt", attempt+1, "retry_delay_ms", f.Delays[attempt].Milliseconds())
		} else if err != nil {
			if !retry || !retryable(err) {
				return "", fmt.Errorf("抓 %s 失敗：%v", what, err)
			}
			slog.Warn("抓 "+what+" 逾時或連線失敗，準備重試", "url", url, "error", err, "attempt", attempt+1, "retry_delay_ms", f.Delays[attempt].Milliseconds())
		} else if code < 200 || code > 299 {
			return "", fmt.Errorf("%s回 HTTP %s", what, status)
		} else {
			return body, nil
		}
		if !sleepCtx(ctx, f.Delays[attempt]) {
			return "", fmt.Errorf("抓 %s 失敗：%v", what, ctx.Err())
		}
		attempt++
	}
}

func InstalledVersionScript(kind string) string {
	return strings.TrimRight(tools.LoginAbsSh(kind), " \t\r\n") + `; printf 'AM_VER=%s\n' "$([ -n "$p" ] && ` + muse.VersionEnvPrefix + ` "$p" --version 2>/dev/null </dev/null | head -1 | tr -d '\r')"`
}

func ParseInstalledVersion(kind, out string) (string, error) {
	line := ""
	for _, l := range rustLines(out) {
		if _, v, ok := strings.Cut(l, "AM_VER="); ok {
			line = strings.TrimSpace(v)
			break
		}
	}
	if v, ok := cliVersionString(line); ok {
		return v, nil
	}
	return "", fmt.Errorf("`%s --version` 回了「%s」，看不出版本", kind, strings.TrimSpace(out))
}
