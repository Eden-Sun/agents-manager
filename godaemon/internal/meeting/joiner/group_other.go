//go:build !unix

package joiner

import "os/exec"

func ownGroup(*exec.Cmd) {}
