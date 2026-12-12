//go:build unix

package hostexec

import (
	"os/exec"
	"syscall"
)

func setupProc(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return nil
}

func termProc(cmd *exec.Cmd) bool {
	if cmd.Process.Signal(syscall.Signal(0)) != nil {
		return false
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) == nil
}

func killProc(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}

var signalGroup = func(pgid int, sig syscall.Signal) { _ = syscall.Kill(-pgid, sig) }
