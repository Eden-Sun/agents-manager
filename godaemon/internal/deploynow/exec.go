package deploynow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	GitTimeout  = 20 * time.Second
	KickTimeout = 20 * time.Second
	waitDelay   = time.Second
)

type Output struct {
	Stdout []byte
	Stderr []byte
	Code   int
	Exited bool
}

func (o Output) Success() bool { return o.Exited && o.Code == 0 }

type Git interface {
	Run(ctx context.Context, repo string, args ...string) (Output, error)
}

type Kicker interface {
	Kick(ctx context.Context) error
}

type Actions interface {
	Kicker
	FetchMain(ctx context.Context, repo string) error
	WriteRequest(ctx context.Context, path string, body []byte) error
	RemoveRequest(ctx context.Context, path string) error
}

func lossy(b []byte) string { return strings.ToValidUTF8(string(b), "�") }

func runCommand(ctx context.Context, timeout time.Duration, env []string, program string, args ...string) (out Output, timedOut bool, err error) {
	run, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(run, program, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.WaitDelay = waitDelay
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	if err != nil && ctx.Err() != nil {
		return Output{}, false, ctx.Err()
	}
	if err != nil && errors.Is(run.Err(), context.DeadlineExceeded) {
		return Output{}, true, run.Err()
	}
	out = Output{Stdout: []byte(stdout.String()), Stderr: []byte(stderr.String())}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return Output{}, false, err
	}
	out.Code = cmd.ProcessState.ExitCode()
	out.Exited = out.Code >= 0
	return out, false, nil
}

type ExecGit struct{}

func (ExecGit) Run(ctx context.Context, repo string, args ...string) (Output, error) {
	out, timedOut, err := runCommand(ctx, GitTimeout, []string{"GIT_TERMINAL_PROMPT=0"}, "git", append([]string{"-C", repo}, args...)...)
	switch {
	case timedOut:
		return Output{}, fmt.Errorf("git %s timed out", strings.Join(args, " "))
	case err != nil:
		return Output{}, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

type SchedulerKick struct {
	Program string
	Args    []string
	Env     []string
	Timeout time.Duration
}

func SchedulerKickForThisHost() SchedulerKick {
	uid := os.Getuid()
	switch runtime.GOOS {
	case "windows":
		return SchedulerKick{Timeout: KickTimeout}
	case "linux":
		_, has := os.LookupEnv("XDG_RUNTIME_DIR")
		return systemdKick(uid, has)
	}
	return launchdKick(uid)
}

func launchdKick(uid int) SchedulerKick {
	return SchedulerKick{Program: "launchctl", Args: []string{"kickstart", "gui/" + strconv.Itoa(uid) + "/" + LaunchdLabel}, Timeout: KickTimeout}
}

func systemdKick(uid int, hasRuntimeDir bool) SchedulerKick {
	k := SchedulerKick{Program: "systemctl", Args: []string{"--user", "start", "--no-block", SystemdUnit}, Timeout: KickTimeout}
	if !hasRuntimeDir {
		k.Env = []string{"XDG_RUNTIME_DIR=/run/user/" + strconv.Itoa(uid)}
	}
	return k
}

func (k SchedulerKick) Kick(ctx context.Context) error {
	if k.Program == "" {
		return errors.New("unsupported_on_windows: daemon update scheduler")
	}
	out, timedOut, err := runCommand(ctx, k.Timeout, k.Env, k.Program, k.Args...)
	switch {
	case timedOut:
		return fmt.Errorf("%s 等了 %d 毫秒沒有回來（user bus 可能卡住），已結束", k.Program, k.Timeout.Milliseconds())
	case err != nil:
		return fmt.Errorf("%s: %w", k.Program, err)
	case out.Success():
		return nil
	}
	if msg := strings.TrimSpace(lossy(out.Stderr)); msg != "" {
		return errors.New(msg)
	}
	rc := "None"
	if out.Exited {
		rc = fmt.Sprintf("Some(%d)", out.Code)
	}
	return fmt.Errorf("%s %s rc=%s", k.Program, strings.Join(k.Args, " "), rc)
}

type LiveActions struct {
	Git       Git
	Scheduler Kicker
}

var _ Actions = LiveActions{}

func (a LiveActions) Kick(ctx context.Context) error { return a.Scheduler.Kick(ctx) }

func (a LiveActions) FetchMain(ctx context.Context, repo string) error {
	out, err := a.Git.Run(ctx, repo, "fetch", "-q", "origin", "main")
	if err != nil {
		return err
	}
	if !out.Success() {
		return errors.New(strings.TrimSpace(lossy(out.Stderr)))
	}
	return nil
}

func (LiveActions) WriteRequest(_ context.Context, path string, body []byte) error {
	tmp := filepath.Join(filepath.Dir(path), fmt.Sprintf("%s.tmp-%d", filepath.Base(path), os.Getpid()))
	if err := os.WriteFile(tmp, body, 0o666); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (LiveActions) RemoveRequest(_ context.Context, path string) error { return os.Remove(path) }
