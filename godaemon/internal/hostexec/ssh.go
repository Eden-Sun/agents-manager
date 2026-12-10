package hostexec

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const masterReapWait = 5 * time.Second

type SSH struct {
	Program string
}

var _ ports.SSHPort = SSH{}

func (SSH) PortMode() ports.Mode { return ports.ModeLive }

func (s SSH) program() string {
	if s.Program == "" {
		return "ssh"
	}
	return s.Program
}

type sshMaster struct {
	cmd    *exec.Cmd
	stderr io.ReadCloser
	done   chan struct{}
}

func (mp *sshMaster) Pid() int              { return mp.cmd.Process.Pid }
func (mp *sshMaster) Done() <-chan struct{} { return mp.done }

func (mp *sshMaster) Kill() {
	_ = mp.cmd.Process.Kill()
	select {
	case <-mp.done:
	case <-time.After(masterReapWait):
	}
	_ = mp.stderr.Close()
}

func (s SSH) StartMaster(ctx context.Context, host string, args []string) (ports.SSHMaster, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.Command(s.program(), args...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("spawn ssh master: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("spawn ssh master: %w", err)
	}
	mp := &sshMaster{cmd: cmd, stderr: stderr, done: make(chan struct{})}
	go func() {
		_, _ = cmd.Process.Wait()
		close(mp.done)
	}()
	go logMasterStderr(host, stderr)
	return mp, nil
}

func logMasterStderr(host string, r io.ReadCloser) {
	defer r.Close()
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		if line := sc.Text(); line != "" {
			slog.Warn("ssh master", "host", host, "line", line)
		}
	}
}

func (s SSH) Control(ctx context.Context, args []string) ([]byte, error) {
	return exec.CommandContext(ctx, s.program(), args...).CombinedOutput()
}
