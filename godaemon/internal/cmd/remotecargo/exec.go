package remotecargo

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"time"
)

type execEnv struct {
	starter starter
	auth    sshAuth
	rsync   string
	stdout  io.Writer
	stderr  io.Writer
	stop    stopFunc
	pause   time.Duration
}

func (e execEnv) out() io.Writer {
	if e.stdout == nil {
		return io.Discard
	}
	return e.stdout
}

func (e execEnv) errw() io.Writer {
	if e.stderr == nil {
		return io.Discard
	}
	return e.stderr
}

func hostShell(r remoteCfg, a sshAuth, script string) (command, error) {
	if r.isLocal() {
		return command{Name: "sh", Args: []string{"-c", script}}, nil
	}
	return hostShellCommand(r, a, script)
}

func hostScriptOutput(e execEnv, r remoteCfg, script, what string) (int, []byte, []byte, error) {
	cmd, err := hostShell(r, e.auth, script)
	if err != nil {
		return 0, nil, nil, err
	}
	var out, errb bytes.Buffer
	code, err := runProc(e.starter, cmd, runSpec{stdout: &out, stderr: &errb, stop: e.stop})
	if err != nil {
		return code, nil, nil, fmt.Errorf("%s: %w", what, err)
	}
	return code, out.Bytes(), errb.Bytes(), nil
}

func hostScriptStatus(e execEnv, r remoteCfg, script, what string) (int, error) {
	cmd, err := hostShell(r, e.auth, script)
	if err != nil {
		return 0, err
	}
	code, err := runProc(e.starter, cmd, runSpec{stdout: e.out(), stderr: e.errw(), stop: e.stop})
	if err != nil {
		return code, fmt.Errorf("%s: %w", what, err)
	}
	return code, nil
}

func pauseWithStop(d time.Duration, stop stopFunc) error {
	until := time.Now().Add(d)
	for time.Now().Before(until) {
		if stop != nil {
			if err := stop(); err != nil {
				return err
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}

var errNoRsync = errors.New("remote Cargo requires `rsync` on the daemon host")
