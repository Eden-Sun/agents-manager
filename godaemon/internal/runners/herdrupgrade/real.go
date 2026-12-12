package herdrupgrade

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	stagingDir    = "herdr-staging"
	fenceAttempts = 3
)

type HostAuthority interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Resolve(host ports.HostID) (hostexec.HostEntry, bool)
}

type RealOps struct {
	Auth     HostAuthority
	Exec     ports.HostExecPort
	DataDir  string
	Instance string
}

func (r RealOps) For(ctx context.Context, host string) (Ops, bool) {
	if r.Auth == nil || r.Exec == nil {
		return nil, false
	}
	if host == hosts.LocalHost {
		fence, err := r.Auth.CurrentFence(ctx, host)
		if err != nil || fence == nil {
			return nil, false
		}
		return &real{RealOps: r, host: host}, true
	}
	entry, ok := r.Auth.Resolve(host)
	if !ok {
		return nil, false
	}
	return &real{RealOps: r, host: host, target: &entry.Cfg}, true
}

type real struct {
	RealOps
	host   string
	target *hosts.HostCfg
}

var _ Ops = (*real)(nil)

func (r *real) fence(ctx context.Context) (ports.HostFence, error) {
	if r.target == nil {
		fence, err := r.Auth.CurrentFence(ctx, r.host)
		if err != nil {
			return ports.HostFence{}, err
		}
		if fence == nil {
			return ports.HostFence{}, fmt.Errorf("沒有 %s 主機", r.host)
		}
		return *fence, nil
	}
	entry, ok := r.Auth.Resolve(r.host)
	if !ok {
		return ports.HostFence{}, fmt.Errorf("沒有 %s 主機", r.host)
	}
	if entry.Cfg.SSH != r.target.SSH || entry.Cfg.SSHPort != r.target.SSHPort || !slices.Equal(entry.Cfg.SSHOpts, r.target.SSHOpts) {
		return ports.HostFence{}, errors.New("更新途中主機的 SSH 目標改了，不再對它執行指令")
	}
	return ports.HostFence{HostID: r.host, Generation: entry.Generation}, nil
}

func (r *real) run(ctx context.Context, script string, timeout time.Duration) (string, error) {
	var res ports.ExecResult
	var err error
	for attempt := 1; ; attempt++ {
		var fence ports.HostFence
		if fence, err = r.fence(ctx); err != nil {
			break
		}
		res, err = r.Exec.Exec(ports.WithExecBudget(ctx, timeout), fence, script, nil)
		var pe *ports.PortError
		if attempt < fenceAttempts && errors.As(err, &pe) && pe.Kind == ports.PortConflict {
			continue
		}
		break
	}
	if r.target == nil {
		return localResult(res, err, timeout)
	}
	out, err := remoteResult(res, err, r.target.SSH, timeout)
	if err != nil {
		return "", fmt.Errorf("SSH %s：%w", r.host, err)
	}
	return out, nil
}

func (r *real) runWithPath(ctx context.Context, script string, timeout time.Duration) (string, error) {
	if r.target != nil {
		script = hosts.RemotePathPrefix(r.target.RemotePath) + script
	}
	return r.run(ctx, script, timeout)
}

func localResult(res ports.ExecResult, err error, timeout time.Duration) (string, error) {
	if errors.Is(err, context.DeadlineExceeded) {
		return "", errors.New("超過 " + debugDuration(timeout))
	}
	if err != nil {
		return "", err
	}
	text := res.Stdout + res.Stderr
	if res.ExitCode == 0 {
		return text, nil
	}
	rc := fmt.Sprintf("Some(%d)", res.ExitCode)
	if res.ExitCode < 0 {
		rc = "None"
	}
	return "", fmt.Errorf("rc=%s %s", rc, strings.TrimSpace(text))
}

func remoteResult(res ports.ExecResult, err error, target string, timeout time.Duration) (string, error) {
	if errors.Is(err, context.DeadlineExceeded) {
		return "", fmt.Errorf("ssh to %s timed out after %ds", target, int64(timeout/time.Second))
	}
	if err != nil {
		return "", err
	}
	if res.ExitCode == 0 {
		return res.Stdout, nil
	}
	stderr := strings.TrimSpace(res.Stderr)
	if stderr == "" {
		stderr = "no stderr"
	}
	return "", fmt.Errorf("ssh %s failed (exit status: %d): %s", target, res.ExitCode, stderr)
}

func (r *real) stagingVersionDir(ctx context.Context, version string) (string, error) {
	if r.target == nil {
		return path.Join(r.DataDir, stagingDir, version), nil
	}
	home, err := r.run(ctx, `printf '%s' "$HOME"`, 15*time.Second)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(home, "/") {
		return "", errors.New("遠端 HOME 不是絕對路徑")
	}
	return path.Join(home, hosts.RemoteRootFor(r.Instance, r.Instance != ""), stagingDir, version), nil
}

func (r *real) asset(ctx context.Context) (string, error) {
	platform, err := r.run(ctx, "uname -s; uname -m", 15*time.Second)
	if err != nil {
		return "", err
	}
	return assetFor(platform)
}

func (r *real) InstallPath(ctx context.Context, session string) (string, error) {
	script, err := programScript(session)
	if err != nil {
		return "", err
	}
	out, err := r.run(ctx, script, 15*time.Second)
	if err != nil {
		return "", err
	}
	p := strings.TrimSpace(out)
	if !strings.HasPrefix(p, "/") {
		return "", errors.New("binary 路徑不是絕對路徑")
	}
	return p, nil
}

func (r *real) CLIPath(ctx context.Context, server string) (string, bool, error) {
	out, err := r.runWithPath(ctx, cliScript(server), 15*time.Second)
	if err != nil {
		return "", false, err
	}
	p := strings.TrimSpace(out)
	if p == "" {
		return "", false, nil
	}
	if !strings.HasPrefix(p, "/") {
		return "", false, errors.New("CLI 路徑不是絕對路徑")
	}
	return p, true, nil
}

func (r *real) Staging(ctx context.Context, version string) (string, error) {
	dir, err := r.stagingVersionDir(ctx, version)
	if err != nil {
		return "", err
	}
	if _, err := r.run(ctx, "set -eu\nmkdir -p "+hosts.SHQuote(dir), 15*time.Second); err != nil {
		return "", err
	}
	return path.Join(dir, "herdr"), nil
}

func (r *real) Cleanup(ctx context.Context, version string) error {
	dir, err := r.stagingVersionDir(ctx, version)
	if err != nil {
		return err
	}
	_, err = r.run(ctx, "rm -rf "+hosts.SHQuote(dir), 15*time.Second)
	return err
}

func (r *real) Download(ctx context.Context, version, dest string) error {
	asset, err := r.asset(ctx)
	if err != nil {
		return err
	}
	_, err = r.run(ctx, downloadScript(version, asset, dest), 320*time.Second)
	return err
}

func (r *real) VerifyDownload(ctx context.Context, version, file string) error {
	asset, err := r.asset(ctx)
	if err != nil {
		return err
	}
	body, err := r.run(ctx, releaseInfoScript(version), 40*time.Second)
	if err != nil {
		return err
	}
	want, err := publishedDigest(body, asset)
	if err != nil {
		return err
	}
	digest, err := r.run(ctx, digestScript(file), 30*time.Second)
	if err != nil {
		return err
	}
	got := ""
	if f := strings.Fields(digest); len(f) > 0 {
		got = strings.ToLower(f[0])
	}
	if got != want {
		return fmt.Errorf("%s sha256 是 %s，公布的是 %s", asset, got, want)
	}
	return nil
}

func (r *real) PreflightRestart(ctx context.Context, session, install string) error {
	script, err := preflightScript(session, install)
	if err != nil {
		return err
	}
	_, err = r.run(ctx, script, 15*time.Second)
	return err
}

func (r *real) BinaryVersion(ctx context.Context, file string) (string, error) {
	out, err := r.run(ctx, versionScript(file), 15*time.Second)
	if err != nil {
		return "", err
	}
	v, ok := herdr.CLIVersionString(out)
	if !ok {
		return "", errors.New("看不懂 --version：" + out)
	}
	return v, nil
}

func (r *real) Swap(ctx context.Context, staging, install, from string) (string, error) {
	backup := backupPath(install, from)
	if _, err := r.run(ctx, swapScript(staging, install, backup), 60*time.Second); err != nil {
		return "", err
	}
	return backup, nil
}

func (r *real) SwapOutcomeUncertain() bool { return r.target != nil }

func (r *real) Rollback(ctx context.Context, backup, install string) error {
	_, err := r.run(ctx, rollbackScript(backup, install), 60*time.Second)
	return err
}

func (r *real) RestartServer(ctx context.Context, session string) error {
	script, err := restartScript(session)
	if err != nil {
		return err
	}
	_, err = r.run(ctx, script, 60*time.Second)
	return err
}

func backupPath(install, from string) string {
	return sibling(install, path.Base(install)+".bak-"+from)
}

type ClientPinger struct {
	Client func(host string) *herdr.Client
}

func (p ClientPinger) PingHost(ctx context.Context, host string) (herdr.Pong, error) {
	c := p.Client(host)
	if c == nil {
		return herdr.Pong{}, fmt.Errorf("沒有 %s 主機", host)
	}
	pong, err := c.PingContext(ctx)
	if err != nil {
		return herdr.Pong{}, fmt.Errorf("ping：%w", err)
	}
	return pong, nil
}
