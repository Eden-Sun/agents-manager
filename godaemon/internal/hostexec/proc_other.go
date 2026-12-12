//go:build !unix

package hostexec

import (
	"errors"
	"os/exec"
	"syscall"
)

func setupProc(cmd *exec.Cmd) error {
	return errors.New("unsupported_on_windows: POSIX shell execution")
}

func termProc(cmd *exec.Cmd) bool { return false }

func killProc(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

var signalGroup = func(pgid int, sig syscall.Signal) {}
