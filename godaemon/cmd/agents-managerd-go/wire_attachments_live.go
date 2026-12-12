package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/attachsweep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type liveAttachments struct {
	c *core
}

func attachPort(c *core) apicore.AttachmentFiles {
	if c.rt.Mode == ports.ModeLive {
		return liveAttachments{c: c}
	}
	return apicore.ShadowAttachments{Root: c.shadowDir, RootDir: c.shadowRoot}
}

func (liveAttachments) PortMode() ports.Mode { return ports.ModeLive }

func (l liveAttachments) Host(_ context.Context, name string) (local, configured bool) {
	if name == "" || name == hosts.LocalHost {
		return true, true
	}
	if l.c.hosts.cfg != nil {
		if cfg, err := l.c.hosts.cfg.Get(); err == nil {
			for _, h := range cfg.Hosts {
				if h.Name == name {
					return false, true
				}
			}
		}
	}
	if slices.Contains(l.c.hosts.auth.Names(), name) {
		return false, true
	}
	return false, false
}

func (liveAttachments) Writes(bool) bool { return true }

func (l liveAttachments) DataDir() string { return l.c.opts.dataDir }

func (l liveAttachments) Write(ctx context.Context, w apicore.AttachmentWrite) error {
	if w.Local {
		projectDir := strings.TrimRight(w.ProjectDir, "/")
		dir, err := fsbound.CreateBoundDirs(projectDir, []string{".agents-manager", "attachments"})
		if err != nil {
			return err
		}
		defer dir.Close()
		if gi, err := fsbound.CreateNewFileIn(dir, ".gitignore", 0o644); err == nil {
			_, _ = gi.Write([]byte("*\n"))
			_ = gi.Close()
		} else if !errors.Is(err, os.ErrExist) {
			return err
		}
		return writeBoundAttachment(dir, w.File, w.Data)
	}

	if err := os.MkdirAll(l.c.opts.dataDir, 0o700); err != nil {
		return err
	}
	botDir := filepath.Base(filepath.Dir(w.LocalPath))
	dir, err := fsbound.CreateBoundDirs(l.c.opts.dataDir, []string{"attachments", botDir})
	if err != nil {
		return err
	}
	if err := writeBoundAttachment(dir, w.File, w.Data); err != nil {
		_ = dir.Close()
		return err
	}
	_ = dir.Close()

	fence, err := l.c.hosts.auth.Fence(ctx, w.Host)
	if err != nil {
		return err
	}
	if fence == nil {
		return fmt.Errorf("host %q not ready", w.Host)
	}
	if err := l.execOK(ports.WithExecBudget(ctx, 30*time.Second), *fence, remoteAttachmentPrepareScript(w.Dir), nil); err != nil {
		return err
	}
	return l.execOK(ports.WithExecBudget(ctx, 60*time.Second), *fence, remoteSSHPutScript(w.Dir, w.AgentPath), w.Data)
}

func (l liveAttachments) Cleanup(ctx context.Context, w apicore.AttachmentWrite) {
	if w.Local {
		projectDir := strings.TrimRight(w.ProjectDir, "/")
		if dir, err := fsbound.OpenBoundDir(projectDir, []string{".agents-manager", "attachments"}, nil); err == nil {
			_ = fsbound.UnlinkIn(dir, w.File)
			_ = dir.Close()
		}
		return
	}
	botDir := filepath.Base(filepath.Dir(w.LocalPath))
	if dir, err := fsbound.OpenBoundDir(l.c.opts.dataDir, []string{"attachments", botDir}, nil); err == nil {
		_ = fsbound.UnlinkIn(dir, w.File)
		_ = dir.Close()
	}
	fence, err := l.c.hosts.auth.Fence(ctx, w.Host)
	if err != nil || fence == nil {
		return
	}
	_ = l.execOK(ports.WithExecBudget(ctx, 15*time.Second), *fence, attachsweep.RemoteRemoveScript(w.AgentPath), nil)
}

func (l liveAttachments) execOK(ctx context.Context, fence ports.HostFence, script string, stdin []byte) error {
	res, err := l.c.rt.HostExec.Exec(ctx, fence, script, stdin)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = fmt.Sprintf("exit status %d", res.ExitCode)
		}
		return errors.New(msg)
	}
	return nil
}

func writeBoundAttachment(dir *os.File, name string, data []byte) error {
	f, err := fsbound.CreateNewFileIn(dir, name, 0o644)
	if err != nil {
		return err
	}
	n, werr := f.Write(data)
	if werr == nil && n < len(data) {
		werr = os.ErrInvalid
	}
	cerr := f.Close()
	if werr != nil {
		_ = fsbound.UnlinkIn(dir, name)
		return werr
	}
	if cerr != nil {
		_ = fsbound.UnlinkIn(dir, name)
		return cerr
	}
	return nil
}

func remoteAttachmentPrepareScript(dir string) string {
	parent := path.Dir(dir)
	return fmt.Sprintf(
		"d=%s\nd2=%s\n"+
			"[ ! -L \"$d\" ] || { echo \"refusing: $d is a symlink\" >&2; exit 1; }\n"+
			"[ ! -L \"$d2\" ] || { echo \"refusing: $d2 is a symlink\" >&2; exit 1; }\n"+
			"mkdir -p \"$d2\" || exit 1\n"+
			"set -C\n"+
			"{ printf '*\\n' > \"$d2/.gitignore\"; } 2>/dev/null || true\n",
		hosts.SHQuote(parent), hosts.SHQuote(dir),
	)
}

func remoteSSHPutScript(dir, remotePath string) string {
	return fmt.Sprintf(
		"d=%s\np=%s\n"+
			"[ ! -L \"$p\" ] || { echo \"refusing: $p is a symlink\" >&2; exit 1; }\n"+
			"[ ! -L \"$d\" ] || { echo \"refusing: $d is a symlink\" >&2; exit 1; }\n"+
			"mkdir -p \"$d\" || exit 1\n"+
			"set -C\n"+
			"t=\"$d/.am-put.$$\"\n"+
			"cat > \"$t\" && mv -f \"$t\" \"$p\" || { rm -f \"$t\"; exit 1; }\n",
		hosts.SHQuote(dir), hosts.SHQuote(remotePath),
	)
}
