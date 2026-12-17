package releasetriage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const (
	ghTimeout     = 40 * time.Second
	ghOutputLimit = 64 << 20
	exitNotExec   = 126
	exitNotFound  = 127
)

type GhRunner interface {
	ports.ModeMarker
	Run(ctx context.Context, bin string, args []string) (string, error)
}

type HostExecGh struct {
	Exec  ports.HostExecPort
	Fence func(context.Context) (ports.HostFence, error)
}

func (g HostExecGh) PortMode() ports.Mode {
	if g.Exec == nil {
		return ports.ModeReplay
	}
	return g.Exec.PortMode()
}

func (g HostExecGh) Run(ctx context.Context, bin string, args []string) (string, error) {
	head := strings.Join(args[:min(2, len(args))], " ")
	if g.PortMode() != ports.ModeLive {
		return "", ports.NewPortError(ports.PortUnavailable, "影子模式不執行 gh（gh "+head+"）")
	}
	if g.Fence == nil {
		return "", ports.NewPortError(ports.PortUnavailable, "gh 無法執行（"+bin+"）：本機 host fence 尚未接上")
	}
	fence, err := g.Fence(ctx)
	if err != nil {
		return "", fmt.Errorf("gh 無法執行（%s）：取得本機 host fence 失敗：%w", bin, err)
	}
	var script strings.Builder
	script.WriteString(`export PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH" NO_COLOR=1; unset CLICOLOR_FORCE FORCE_COLOR; exec ` + hosts.SHQuote(bin))
	for _, a := range args {
		script.WriteString(" " + hosts.SHQuote(a))
	}
	runCtx, cancel := context.WithTimeout(ports.WithExecOutputLimit(ports.WithExecBudget(ctx, ghTimeout), ghOutputLimit), ghTimeout)
	defer cancel()
	res, err := g.Exec.Exec(runCtx, fence, script.String(), nil)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return "", fmt.Errorf("gh %s 逾時", args[0])
		}
		return "", fmt.Errorf("gh 無法執行（%s）：%w", bin, err)
	}
	stderr := strings.TrimSpace(utf8lossy.String([]byte(res.Stderr)))
	switch {
	case res.ExitCode == exitNotFound || res.ExitCode == exitNotExec:
		return "", fmt.Errorf("gh 無法執行（%s）：%s", bin, stderr)
	case res.ExitCode != 0:
		if stderr == "" {
			stderr = fmt.Sprintf("exit status: %d", res.ExitCode)
		}
		return "", fmt.Errorf("gh %s 失敗：%s", head, stderr)
	case res.StdoutTruncated:
		return "", fmt.Errorf("gh %s 失敗：輸出超過上限", head)
	}
	return utf8lossy.String([]byte(res.Stdout)), nil
}

type gh struct {
	run  GhRunner
	bin  string
	repo string
}

func (s *Service) ghFor(cfg config.ReleaseTriageCfg) gh {
	out := gh{run: s.Gh, bin: "gh"}
	if cfg.GhBin != nil && strings.TrimSpace(*cfg.GhBin) != "" {
		out.bin = *cfg.GhBin
	}
	if cfg.Repo != nil {
		out.repo = *cfg.Repo
	}
	return out
}

func (g gh) do(ctx context.Context, args ...string) (string, error) {
	if g.run == nil {
		return "", ports.NewPortError(ports.PortUnavailable, "release-triage 的 gh 執行介面尚未接上")
	}
	return g.run.Run(ctx, g.bin, args)
}

func Unavailable(err error) bool {
	var p *ports.PortError
	return errors.As(err, &p) && p.Kind == ports.PortUnavailable
}

func fatal(ctx context.Context, g gh, err error) bool {
	if ctx.Err() != nil {
		return true
	}
	return (g.run == nil || g.run.PortMode() != ports.ModeLive) && Unavailable(err)
}
