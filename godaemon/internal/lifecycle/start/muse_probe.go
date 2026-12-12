package start

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const museLaunchWait = 30 * time.Second

type museProbeClient interface {
	MusePaneState(ctx context.Context, pane string) (*ports.HerdrPaneInfo, ports.HerdrPaneShell, error)
	MuseProbe(ctx context.Context, pane, line, marker string) (string, error)
	MuseStart(ctx context.Context, name, pane string, args []string, timeoutMS uint64) (herdr.AgentInfo, error)
}

func museShellPID(pane string, info *ports.HerdrPaneInfo, shell ports.HerdrPaneShell, expected int64) (int64, bool, error) {
	if info == nil || info.ID != pane || info.Dead || info.Agent != nil {
		return 0, false, errors.New("muse target is no longer an unoccupied pane")
	}
	if shell.ShellPID == nil {
		return 0, false, nil
	}
	pid := *shell.ShellPID
	if expected != 0 && pid != expected {
		return 0, false, errors.New("muse target shell changed")
	}
	if pid <= 0 || len(shell.ForegroundProcesses) != 1 {
		return pid, false, nil
	}
	fg := shell.ForegroundProcesses[0]
	if fg.PID == nil || *fg.PID != pid || len(fg.Argv) == 0 {
		return pid, false, nil
	}
	switch strings.TrimPrefix(path.Base(fg.Argv[0]), "-") {
	case "bash", "zsh", "sh", "dash", "ksh":
		return pid, true, nil
	default:
		return 0, false, errors.New("muse target shell is unsupported")
	}
}

func (s *Service) checkMuseShim(ctx context.Context, client museProbeClient, pane, dir string) error {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	tag := hex.EncodeToString(nonce[:])
	marker := "AMJ" + tag
	shim := herdr.ShQuote(path.Join(dir, "muse"))
	export := strings.TrimSpace(s.d.Effects.ShimExportLine(herdr.ShQuote(dir)))
	if export == "" {
		return errors.New("muse PATH setup is unavailable")
	}
	line := " if " + export + " && hash -r && " + strings.TrimSpace(muse.PaneUnsetLine()) +
		" && [ \"$(command -v muse)\" = " + shim + " ] && [ -x " + shim + " ]; then " +
		"printf '\\n%s%s+\\n' AMJ " + tag + "; else printf '\\n%s%s-\\n' AMJ " + tag + "; fi\n"
	out, err := client.MuseProbe(ctx, pane, line, marker)
	if err != nil {
		return err
	}
	for _, row := range strings.Split(out, "\n") {
		if strings.TrimSpace(row) == marker+"+" {
			return nil
		}
	}
	return errors.New("muse PATH check did not confirm the bot shim")
}

func musePaneNotReady(err error) bool {
	var h *herdr.HerdrError
	return errors.As(err, &h) && h.Code == "agent_pane_busy" && strings.Contains(h.Message, "not an available shell")
}
