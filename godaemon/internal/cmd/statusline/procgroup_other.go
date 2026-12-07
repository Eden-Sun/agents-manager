//go:build !unix

package statusline

import "os/exec"

const supported = false

func configureGroup(cmd *exec.Cmd) {}

func killGroup(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
}
