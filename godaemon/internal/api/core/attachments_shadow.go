package core

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type ShadowAttachments struct {
	Root    *os.Root
	RootDir string
	Hosts   func(ctx context.Context, name string) (local, configured bool)
}

func (ShadowAttachments) PortMode() ports.Mode { return ports.ModeReplay }

func (s ShadowAttachments) Host(ctx context.Context, name string) (bool, bool) {
	if s.Hosts == nil {
		return name == "local", name == "local"
	}
	return s.Hosts(ctx, name)
}

func (ShadowAttachments) Writes(local bool) bool { return local }

func (s ShadowAttachments) DataDir() string { return s.RootDir }

func mirrored(p string) string {
	return path.Join("attachfs", strings.TrimLeft(path.Clean("/"+p), "/"))
}

func (s ShadowAttachments) Write(_ context.Context, w AttachmentWrite) error {
	if !w.Local {
		return ports.NewPortError(ports.PortUnavailable, "shadow 模式不對外：remote attachment")
	}
	if fi, err := os.Stat(w.ProjectDir); err != nil {
		return fmt.Errorf("create %s: %w", w.Dir, err)
	} else if !fi.IsDir() {
		return fmt.Errorf("create %s: %w", w.Dir, syscall.ENOTDIR)
	}
	real := w.ProjectDir
	for _, part := range []string{".agents-manager", "attachments"} {
		real = path.Join(real, part)
		fi, err := os.Lstat(real)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return fmt.Errorf("create %s: %w", w.Dir, err)
		}
		if !fi.IsDir() {
			return fmt.Errorf("create %s: %w", w.Dir, syscall.ENOTDIR)
		}
	}
	base := mirrored(w.ProjectDir)
	if err := s.Root.MkdirAll(base, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", w.Dir, err)
	}
	cur := base
	for _, part := range []string{".agents-manager", "attachments"} {
		cur = path.Join(cur, part)
		if err := s.Root.Mkdir(cur, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("create %s: %w", w.Dir, err)
		}
		if fi, err := s.Root.Lstat(cur); err != nil || !fi.IsDir() {
			return fmt.Errorf("create %s: not a directory", w.Dir)
		}
	}
	if f, err := s.Root.OpenFile(path.Join(cur, ".gitignore"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644); err == nil {
		_, _ = f.Write([]byte("*\n"))
		_ = f.Close()
	}
	f, err := s.Root.OpenFile(path.Join(cur, w.File), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("write %s: %w", w.AgentPath, err)
	}
	_, werr := f.Write(w.Data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fmt.Errorf("write %s: %w", w.AgentPath, werr)
	}
	return nil
}

func (s ShadowAttachments) Cleanup(_ context.Context, w AttachmentWrite) {
	_ = s.Root.Remove(mirrored(w.LocalPath))
}
