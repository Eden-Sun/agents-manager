package muse

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	localShadowTimeout  = 20 * time.Second
	remoteShadowTimeout = 30 * time.Second
)

type Shadow struct{ Exec ports.HostExecPort }

func (s Shadow) EnsureShadow(ctx context.Context, fence ports.HostFence, env map[string]string, home string) error {
	dirs := ShadowDirs(env, home)
	if len(dirs) == 0 {
		return nil
	}
	local := fence.HostID == hosts.LocalHost
	budget := remoteShadowTimeout
	if local {
		budget = localShadowTimeout
	}
	run, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	res, err := s.Exec.Exec(run, fence, ShadowSH(dirs), nil)
	switch {
	case err != nil && local && errors.Is(run.Err(), context.DeadlineExceeded):
		return errors.New("muse shadow dir timed out")
	case err != nil:
		return err
	case res.ExitCode == 0:
		return nil
	case local:
		return errors.New("muse shadow dir failed: " + strings.TrimSpace(res.Stderr))
	}
	return fmt.Errorf("ssh %s failed (exit %d): %s", fence.HostID, res.ExitCode, strings.TrimSpace(res.Stderr))
}
