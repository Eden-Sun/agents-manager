package cliupdate

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func RemoteSh(ctx context.Context, exec ports.HostExecPort, resolver HostResolver, fence ports.HostFence, script string, timeout time.Duration) (string, error) {
	return (&Real{exec: exec, hosts: resolver}).remoteSh(ctx, fence, script, timeout, true)
}

func ExitStatus(code int) string { return exitStatus(code) }

func Tail(s string) string { return tail(s) }

func CompareVersions(a, b string) int { return compareVersions(a, b) }
