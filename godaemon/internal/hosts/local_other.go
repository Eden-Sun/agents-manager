//go:build !unix

package hosts

import (
	"errors"
	"os/exec"
)

func setupProc(cmd *exec.Cmd) error {
	return errors.New("unsupported_on_windows: local POSIX shell")
}

func killProc(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
