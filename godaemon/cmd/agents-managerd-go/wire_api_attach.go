package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/attachsweep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type liveAttachments struct {
	c *core
}

func (c *core) attachmentFiles() apicore.AttachmentFiles {
	if c.rt.Mode == ports.ModeLive {
		return liveAttachments{c: c}
	}
	return apicore.ShadowAttachments{Root: c.shadowDir, RootDir: c.shadowRoot}
}

func (liveAttachments) PortMode() ports.Mode { return ports.ModeLive }

func (a liveAttachments) DataDir() string {
	return a.c.rt.RuntimeMeta.DataDir()
}

func (a liveAttachments) Host(_ context.Context, name string) (local, configured bool) {
	if name == "" || name == hosts.LocalHost {
		return true, true
	}
	if a.c.hosts.auth == nil || !slices.Contains(a.c.hosts.auth.Names(), name) {
		return false, false
	}
	return false, true
}

func (a liveAttachments) Writes(local bool) bool {
	if local {
		return true
	}
	return a.c.hosts.auth != nil && a.c.rt.HostExec != nil && a.c.rt.HostExec.PortMode() == ports.ModeLive
}

func (a liveAttachments) Write(ctx context.Context, w apicore.AttachmentWrite) error {
	if w.Local {
		dirFD, err := fsbound.CreateBoundDirs(w.ProjectDir, []string{".agents-manager", "attachments"})
		if err != nil {
			return fmt.Errorf("create %s: %w", w.Dir, err)
		}
		defer dirFD.Close()
		if gf, gErr := fsbound.CreateNewFileIn(dirFD, ".gitignore", 0o644); gErr == nil {
			_ = writeAllClose(gf, []byte("*\n"))
		}
		f, err := fsbound.CreateNewFileIn(dirFD, w.File, 0o644)
		if err != nil {
			return fmt.Errorf("write %s: %w", w.AgentPath, err)
		}
		if err := writeAllClose(f, w.Data); err != nil {
			_ = fsbound.UnlinkIn(dirFD, w.File)
			return fmt.Errorf("write %s: %w", w.AgentPath, err)
		}
		return nil
	}
	parts, ok := localAttachRelParts(a.DataDir(), w.LocalPath)
	if !ok {
		return fmt.Errorf("invalid local attachment path %q", w.LocalPath)
	}
	localDirFD, err := fsbound.CreatePrivateBoundDirs(a.DataDir(), parts[:2])
	if err != nil {
		return fmt.Errorf("create local attachment dir: %w", err)
	}
	lf, err := fsbound.CreateNewFileIn(localDirFD, parts[2], 0o600)
	if err != nil {
		_ = localDirFD.Close()
		return fmt.Errorf("write %s: %w", w.LocalPath, err)
	}
	if err := writeAllClose(lf, w.Data); err != nil {
		_ = fsbound.UnlinkIn(localDirFD, parts[2])
		_ = localDirFD.Close()
		return fmt.Errorf("write %s: %w", w.LocalPath, err)
	}
	_ = localDirFD.Close()
	if a.c.hosts.auth == nil || a.c.rt.HostExec == nil || a.c.rt.HostExec.PortMode() != ports.ModeLive {
		return ports.NewPortError(ports.PortUnavailable, "attachments remote host requires live exec")
	}
	fence, err := a.c.hosts.auth.Fence(ctx, w.Host)
	if err != nil {
		return err
	}
	if fence == nil {
		return fmt.Errorf("missing host fence for %s", w.Host)
	}
	res, err := a.c.rt.HostExec.Exec(ctx, *fence, remoteAttachmentPrepareScript(w.Dir), nil)
	if err != nil {
		return fmt.Errorf("prepare %s on %s: %w", w.Dir, w.Host, err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("prepare %s on %s failed (exit %d): %s", w.Dir, w.Host, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	if err := a.c.rt.HostExec.WritePrivateFile(ctx, *fence, w.AgentPath, w.Data, 0o600); err != nil {
		return fmt.Errorf("copy attachment to %s:%s: %w", w.Host, w.AgentPath, err)
	}
	return nil
}

func (a liveAttachments) Cleanup(ctx context.Context, w apicore.AttachmentWrite) {
	if w.Local {
		if dirFD, err := fsbound.OpenBoundDir(w.ProjectDir, []string{".agents-manager", "attachments"}, nil); err == nil {
			_ = fsbound.UnlinkIn(dirFD, w.File)
			_ = dirFD.Close()
		}
		return
	}
	if parts, ok := localAttachRelParts(a.DataDir(), w.LocalPath); ok {
		if dirFD, err := fsbound.OpenBoundDir(a.DataDir(), parts[:2], nil); err == nil {
			_ = fsbound.UnlinkIn(dirFD, parts[2])
			_ = dirFD.Close()
		}
	}
	if a.c.hosts.auth == nil || a.c.rt.HostExec == nil || a.c.rt.HostExec.PortMode() != ports.ModeLive {
		return
	}
	if fence, err := a.c.hosts.auth.Fence(ctx, w.Host); err == nil && fence != nil {
		_, _ = a.c.rt.HostExec.Exec(ctx, *fence, attachsweep.RemoteRemoveScript(w.AgentPath), nil)
	}
}

func remoteAttachmentPrepareScript(dir string) string {
	parent := path.Dir(dir)
	return "d1=" + hosts.SHQuote(parent) + "; d2=" + hosts.SHQuote(dir) + "\n" +
		"for x in \"$d1\" \"$d2\"; do\n" +
		"[ ! -L \"$x\" ] || { echo \"refusing: $x is a symlink\" >&2; exit 1; }\n" +
		"done\n" +
		"mkdir -p \"$d2\" || exit 1\n" +
		"set -C\n" +
		"{ printf '*\\n' > \"$d2/.gitignore\"; } 2>/dev/null || true\n"
}

func localAttachRelParts(dataDir, localPath string) ([]string, bool) {
	if dataDir == "" || localPath == "" {
		return nil, false
	}
	rel, err := filepath.Rel(dataDir, localPath)
	if err != nil {
		return nil, false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 3 || parts[0] != "attachments" || parts[1] == "" || parts[2] == "" || parts[1] == "." || parts[1] == ".." || parts[2] == "." || parts[2] == ".." {
		return nil, false
	}
	return parts, true
}

func writeAllClose(f *os.File, data []byte) error {
	for len(data) > 0 {
		n, err := f.Write(data)
		data = data[n:]
		if err != nil {
			_ = f.Close()
			return err
		}
		if n == 0 {
			_ = f.Close()
			return io.ErrShortWrite
		}
	}
	return f.Close()
}
