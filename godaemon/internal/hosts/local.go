package hosts

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type LocalRun struct {
	Status   *os.ProcessState
	Stdout   []byte
	Stderr   []byte
	TimedOut bool
}

type StdinRun struct {
	Status *os.ProcessState
	Stdout []byte
	Stderr []byte
	Wrote  error
}

type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) snapshot() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

const drainGrace = 300 * time.Millisecond

func ShLocal(script string, timeout time.Duration) (LocalRun, error) {
	cmd := exec.Command("/bin/sh", "-c", script)
	var out, errOut syncBuf
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := setupProc(cmd); err != nil {
		return LocalRun{}, err
	}
	if err := cmd.Start(); err != nil {
		return LocalRun{}, fmt.Errorf("spawn /bin/sh: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil && !isExit(err) {
			return LocalRun{}, err
		}
		return LocalRun{Status: cmd.ProcessState, Stdout: out.snapshot(), Stderr: errOut.snapshot()}, nil
	case <-timer.C:
		killProc(cmd)
		grace := time.NewTimer(drainGrace)
		defer grace.Stop()
		select {
		case <-done:
		case <-grace.C:
		}
		return LocalRun{TimedOut: true, Stdout: out.snapshot(), Stderr: errOut.snapshot()}, nil
	}
}

func ShLocalStdout(script string, timeout time.Duration, what string) (string, error) {
	run, err := ShLocal(script, timeout)
	if err != nil {
		return "", err
	}
	if run.TimedOut {
		return "", fmt.Errorf("%s timed out", what)
	}
	return string(run.Stdout), nil
}

func RunWithStdin(cmd *exec.Cmd, data []byte, timeout time.Duration) (StdinRun, bool, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return StdinRun{}, false, err
	}
	var out, errOut syncBuf
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Start(); err != nil {
		return StdinRun{}, false, err
	}
	wrote := make(chan error, 1)
	go func() {
		_, werr := stdin.Write(data)
		_ = stdin.Close()
		wrote <- werr
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil && !isExit(err) {
			return StdinRun{}, false, err
		}
		return StdinRun{Status: cmd.ProcessState, Stdout: out.snapshot(), Stderr: errOut.snapshot(), Wrote: <-wrote}, false, nil
	case <-timer.C:
		killProc(cmd)
		return StdinRun{}, true, nil
	}
}

func RunScriptOverStdin(cmd *exec.Cmd, script string, timeout time.Duration, target string) (string, error) {
	run, timedOut, err := RunWithStdin(cmd, []byte(script), timeout)
	if err != nil {
		return "", fmt.Errorf("run ssh %s: %w", target, err)
	}
	if timedOut {
		return "", fmt.Errorf("ssh to %s timed out after %ds", target, int(timeout.Seconds()))
	}
	if run.Status == nil || !run.Status.Success() {
		msg := strings.TrimSpace(string(run.Stderr))
		if msg == "" {
			msg = "no stderr"
		}
		return "", fmt.Errorf("ssh %s failed (%v): %s", target, run.Status, msg)
	}
	return string(run.Stdout), nil
}

func isExit(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee)
}
