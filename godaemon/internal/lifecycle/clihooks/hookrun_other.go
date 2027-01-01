//go:build !windows

package clihooks

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

func runHookCommand(ctx context.Context, command string, env map[string]string, stdin string) (string, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Env = os.Environ()
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	return string(out), err
}

func shortPath(path string) string { return path }

func installedAgyVersion(context.Context) string { return "" }
