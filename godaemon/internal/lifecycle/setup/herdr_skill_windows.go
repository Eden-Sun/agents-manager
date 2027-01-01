//go:build windows

package setup

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/winenv"
)

const herdrSkillNoWindow = 0x0800_0000

func (d Deps) herdrSkillOutput(ctx context.Context, timeout time.Duration) (string, error) {
	path := winenv.Find("herdr")
	if path == "" {
		return "", errors.New("`herdr --skill` failed: herdr is not on the PATH")
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(bounded, path, "--skill")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: herdrSkillNoWindow}
	cmd.WaitDelay = time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if errors.Is(bounded.Err(), context.DeadlineExceeded) {
		return "", errors.New("`herdr --skill` 逾時（" + formatSeconds(timeout) + "s）")
	}
	if err != nil {
		return "", errors.New("`herdr --skill` failed: " + strings.TrimSpace(stderr.String()+" "+err.Error()))
	}
	return strings.ToValidUTF8(string(out), "\uFFFD"), nil
}
