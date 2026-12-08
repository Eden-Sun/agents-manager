//go:build !unix

package hostexec

import (
	"errors"
	"os/exec"
)

func setupProc(cmd *exec.Cmd) error {
	return errors.New("unsupported_on_windows: POSIX shell execution")
}

func killProc(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
