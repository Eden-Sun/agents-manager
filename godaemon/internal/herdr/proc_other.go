//go:build !unix && !windows

package herdr

import "os/exec"

func configureDetached(cmd *exec.Cmd) {}
