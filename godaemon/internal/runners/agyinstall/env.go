package agyinstall

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

const (
	manifestTimeout = 20 * time.Second
	manifestBodyCap = 8 << 20
)

type Env interface {
	Run(ctx context.Context, fence ports.HostFence, script string, timeout time.Duration) (string, error)
	Manifest(ctx context.Context, platform string) (string, error)
}

type Real struct {
	exec  ports.HostExecPort
	hosts cliupdate.HostResolver
	http  ports.APIHTTPPort
}

var _ Env = (*Real)(nil)

func NewReal(exec ports.HostExecPort, resolver cliupdate.HostResolver, http ports.APIHTTPPort) (*Real, error) {
	if exec == nil || resolver == nil || http == nil {
		return nil, ErrMissingDeps
	}
	return &Real{exec: exec, hosts: resolver, http: http}, nil
}

func (r *Real) Run(ctx context.Context, fence ports.HostFence, script string, timeout time.Duration) (string, error) {
	if fence.HostID != hosts.LocalHost {
		out, err := cliupdate.RemoteSh(ctx, r.exec, r.hosts, fence, script, timeout)
		if err != nil {
			return "", &runError{text: cliupdate.Tail(err.Error()), cause: err}
		}
		return out, nil
	}
	res, err := r.exec.Exec(ports.WithExecOutputLimit(ports.WithExecBudget(ctx, timeout), math.MaxInt64), fence, "exec 2>&1\n"+script, nil)
	if errors.Is(err, context.DeadlineExceeded) {
		return "", fmt.Errorf("超過 %d 秒沒結束，已中止", int64(timeout.Seconds()))
	}
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("%s：%s", cliupdate.ExitStatus(res.ExitCode), cliupdate.Tail(res.Stdout))
	}
	return res.Stdout, nil
}

type runError struct {
	text  string
	cause error
}

func (e *runError) Error() string { return e.text }
func (e *runError) Unwrap() error { return e.cause }

func (r *Real) Manifest(ctx context.Context, platform string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstreamupdate.AgyManifestBase+"/"+platform+".json", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "")
	client := http.Client{Transport: r.http, Timeout: manifestTimeout}
	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("讀不到官方 manifest：%w", err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return "", errors.New("官方 manifest 回 " + res.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, manifestBodyCap))
	if err != nil {
		return "", fmt.Errorf("讀官方 manifest 失敗：%w", err)
	}
	return string(raw), nil
}
