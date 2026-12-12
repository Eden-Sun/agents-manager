package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

var errShareFolderNotOurs = errors.New("not a share folder this daemon just created")

type shareMadeFolders struct {
	mu    sync.Mutex
	byDir map[string]fs.FileInfo
}

func (m *shareMadeFolders) add(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errShareFolderNotOurs
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.byDir == nil {
		m.byDir = map[string]fs.FileInfo{}
	}
	m.byDir[dir] = info
	return nil
}

func (m *shareMadeFolders) take(dir string) (fs.FileInfo, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	info, ok := m.byDir[dir]
	delete(m.byDir, dir)
	return info, ok
}

func (c *core) shareFolderMade(dir string) {
	if c.rt.Mode != ports.ModeLive {
		return
	}
	if err := c.share.made.add(dir); err != nil {
		c.log.Warn("could not record the created share folder; a rollback would leave it in place", "dir", dir, "error", err)
	}
}

func (c *core) shareFolderKept(dir string) { c.share.made.take(dir) }

func (c *core) removeMadeShareFolder(dir string) error {
	made, ok := c.share.made.take(dir)
	if !ok {
		return fmt.Errorf("remove %s: %w", dir, errShareFolderNotOurs)
	}
	settings, ok := c.shareSettings()
	if !ok {
		return errShareSeam
	}
	root, err := filepath.EvalSymlinks(sharecore.FolderRoot(settings.foldersRoot, c.share.admin.Home))
	if err != nil {
		return err
	}
	if root, err = filepath.Abs(root); err != nil {
		return err
	}
	parent, name := filepath.Dir(dir), filepath.Base(dir)
	if parent != root || filepath.Join(parent, name) != dir || parent == dir {
		return fmt.Errorf("remove %s: not directly under the share folders root %s", dir, root)
	}
	bound, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer bound.Close()
	now, err := bound.Lstat(name)
	if err != nil {
		return err
	}
	if !now.IsDir() || !os.SameFile(made, now) {
		return fmt.Errorf("remove %s: %w", dir, errShareFolderNotOurs)
	}
	return bound.RemoveAll(name)
}
