package core

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/attachsweep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type LiveAttachments struct {
	RootDir string
	Fence   func(context.Context, ports.HostID) (*ports.HostFence, error)
	Exec    ports.HostExecPort
}

func (LiveAttachments) PortMode() ports.Mode { return ports.ModeLive }

func (s LiveAttachments) Host(ctx context.Context, name string) (local, configured bool) {
	if name == hosts.LocalHost {
		return true, true
	}
	if s.Fence == nil {
		return false, false
	}
	fence, err := s.Fence(ctx, name)
	return false, err == nil && fence != nil
}

func (s LiveAttachments) Writes(local bool) bool {
	return local || s.Exec != nil && s.Exec.PortMode() == ports.ModeLive
}

func (s LiveAttachments) DataDir() string { return s.RootDir }

func (s LiveAttachments) Write(ctx context.Context, w AttachmentWrite) error {
	if w.Local {
		return writeProjectAttachment(w)
	}
	if !s.Writes(false) || s.Fence == nil {
		return notWired("attachments_remote_host")
	}
	fence, err := s.Fence(ctx, w.Host)
	if err != nil {
		return err
	}
	if fence == nil {
		return fmt.Errorf("host `%s` is not configured", w.Host)
	}
	rel, err := filepath.Rel(s.RootDir, w.LocalPath)
	if err != nil {
		return err
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if !filepath.IsAbs(s.RootDir) || len(parts) != 3 || parts[0] != "attachments" || !ports.ValidID(parts[1]) || parts[2] != w.File {
		return fmt.Errorf("invalid local copy path for attachment")
	}
	return writeAttachmentCopy(s.RootDir, parts[:2], w, func() error {
		put := ports.WithExecBudget(ctx, 120*time.Second)
		res, err := s.Exec.Exec(put, *fence, remoteAttachmentWriteScript(w.Dir, w.AgentPath), w.Data)
		if err == nil && res.ExitCode == 0 {
			return nil
		}
		_, _ = s.Exec.Exec(context.WithoutCancel(ctx), *fence, attachsweep.RemoteRemoveScript(w.AgentPath), nil)
		if err != nil {
			return fmt.Errorf("copy attachment to %s:%s: %w", w.Host, w.AgentPath, err)
		}
		return fmt.Errorf("copy attachment to %s:%s (exit %d): %s", w.Host, w.AgentPath, res.ExitCode, res.Stderr)
	})
}

func (LiveAttachments) Cleanup(context.Context, AttachmentWrite) {}

func remoteAttachmentWriteScript(dir, target string) string {
	return "d1=" + hosts.SHQuote(strings.TrimSuffix(dir, "/attachments")) + "; d2=" + hosts.SHQuote(dir) + "; p=" + hosts.SHQuote(target) + "\n" + `
for x in "$d1" "$d2" "$p"; do
  [ ! -L "$x" ] || { echo "refusing: $x is a symlink" >&2; exit 1; }
done
[ ! -e "$p" ] || [ -f "$p" ] || exit 1
mkdir -p "$d2" || exit 1
set -C
{ printf '*\n' > "$d2/.gitignore"; } 2>/dev/null || true
t="$d2/.am-put.$$"
{
  cat >&3 && mv -f "$t" "$p" || { rm -f "$t"; exit 1; }
} 3>"$t"
`
}
