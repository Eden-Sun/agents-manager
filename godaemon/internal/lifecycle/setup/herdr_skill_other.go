//go:build !windows

package setup

import (
	"context"
	"errors"
	"strings"
	"time"
)

func (d Deps) herdrSkillOutput(ctx context.Context, timeout time.Duration) (string, error) {
	fence, err := d.localFence(ctx)
	if err != nil {
		return "", err
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.Exec.Exec(bounded, fence, "herdr --skill </dev/null", nil)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", errors.New("`herdr --skill` 逾時（" + formatSeconds(timeout) + "s）")
		}
		return "", err
	}
	if res.ExitCode != 0 {
		return "", errors.New("`herdr --skill` failed: " + strings.TrimSpace(res.Stderr))
	}
	return strings.ToValidUTF8(res.Stdout, "�"), nil
}
