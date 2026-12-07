//go:build windows

package herdr

import (
	"os/exec"
	"syscall"
)

const createNoWindow = 0x0800_0000

func configureDetached(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | createNoWindow}
}
