package releasetriage

import (
	"context"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const (
	binaryDiffTimeout = 150 * time.Second
	binaryDiffLimits  = " --timeout 120 --max-bytes 12000 --max-lines 300"
)

type BinaryDiff struct {
	Script string
	Old    string
	New    string
}

func (d BinaryDiff) Run(ctx context.Context, exec ports.HostExecPort, fence ports.HostFence) *string {
	if exec.PortMode() != ports.ModeLive {
		return nil
	}
	script := "exec python3 -I " + hosts.SHQuote(d.Script) + " " + hosts.SHQuote(d.Old) + " " + hosts.SHQuote(d.New) + binaryDiffLimits
	res, err := exec.Exec(ports.WithExecBudget(ctx, binaryDiffTimeout), fence, script, nil)
	if err != nil || res.ExitCode != 0 {
		return nil
	}
	text := strings.TrimSpace(utf8lossy.String([]byte(res.Stdout)))
	if text == "" {
		return nil
	}
	return &text
}
