package hostwire

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	localProbeTimeout  = 10 * time.Second
	remoteProbeTimeout = 30 * time.Second
)

var localKindFind func(kind string) string

type KindProbe struct {
	Mode ports.Mode
	Auth *hostauth.Manager
	Exec ports.HostExecPort
}

var _ ports.KindProbe = KindProbe{}

func (k KindProbe) PortMode() ports.Mode { return k.Mode }

func ProbeCommand(kind string) string {
	return tools.LoginAbsSh(kind) + "; printf '%s\\n' \"$p\""
}

func (k KindProbe) ProbeKind(ctx context.Context, host ports.HostID, kind string) (*string, error) {
	if k.Auth == nil || k.Exec == nil {
		return nil, failed(ErrNotWired)
	}
	fence, err := k.Auth.Fence(ctx, host)
	if err != nil || fence == nil {
		return nil, err
	}
	if host == hosts.LocalHost && localKindFind != nil {
		found := localKindFind(kind)
		return &found, nil
	}
	script := ProbeCommand(kind)
	budget := localProbeTimeout
	if host != hosts.LocalHost {
		entry, ok := k.Auth.Resolve(host)
		if !ok {
			return nil, nil
		}
		script = hosts.RemotePathPrefix(entry.Cfg.RemotePath) + script
		budget = remoteProbeTimeout
	}
	out, err := k.Exec.Exec(ports.WithExecBudget(ctx, budget), *fence, script, nil)
	if err != nil || (host != hosts.LocalHost && out.ExitCode != 0) {
		slog.Warn("kind preflight could not run; continuing", "host", host, "kind", kind, "error", err, "exit", out.ExitCode)
		return nil, nil
	}
	found := strings.TrimSpace(out.Stdout)
	return &found, nil
}
