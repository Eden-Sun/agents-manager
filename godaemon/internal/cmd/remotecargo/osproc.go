package remotecargo

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
)

type osStarter struct{}

func (osStarter) Start(c command) (process, error) {
	cmd := exec.Command(c.Name, c.Args...)
	if c.Env != nil {
		cmd.Env = c.Env
	}
	cmd.Dir = c.Dir
	if c.NewGroup {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, outW, err := outputPipe()
	if err != nil {
		return nil, err
	}
	stderr, errW, err := outputPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = outW
	cmd.Stderr = errW
	err = cmd.Start()
	_ = outW.Close()
	_ = errW.Close()
	if err != nil {
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, err
	}
	return &osProcess{cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderr}, nil
}

func outputPipe() (*eofCloser, *os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	return &eofCloser{f: r}, w, nil
}

type eofCloser struct {
	f *os.File
}

func (c *eofCloser) Read(b []byte) (int, error) {
	n, err := c.f.Read(b)
	if errors.Is(err, io.EOF) {
		_ = c.f.Close()
	}
	return n, err
}

func (c *eofCloser) Close() error {
	return c.f.Close()
}

type osProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *eofCloser
	stderr *eofCloser
}

func (p *osProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *osProcess) Stdout() io.Reader     { return p.stdout }
func (p *osProcess) Stderr() io.Reader     { return p.stderr }

func (p *osProcess) Wait() (int, error) {
	err := p.cmd.Wait()
	if err == nil {
		return 0, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return -1, err
}

func (p *osProcess) Kill() {
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
}
