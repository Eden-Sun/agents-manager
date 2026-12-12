//go:build unix

package core

import (
	"errors"
	"fmt"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
)

func writeProjectAttachment(w AttachmentWrite) error {
	dir, err := fsbound.CreateBoundDirs(w.ProjectDir, []string{".agents-manager", "attachments"})
	if err != nil {
		return fmt.Errorf("create %s: %w", w.Dir, err)
	}
	defer dir.Close()
	_ = writeNewAttachment(dir, ".gitignore", []byte("*\n"))
	if err := writeNewAttachment(dir, w.File, w.Data); err != nil {
		return fmt.Errorf("write %s: %w", w.AgentPath, err)
	}
	return nil
}

func writeAttachmentCopy(root string, parts []string, w AttachmentWrite, put func() error) error {
	dir, err := fsbound.CreateBoundDirs(root, parts)
	if err != nil {
		return fmt.Errorf("create local attachment copy directory: %w", err)
	}
	defer dir.Close()
	if err := writeNewAttachment(dir, w.File, w.Data); err != nil {
		return fmt.Errorf("write %s: %w", w.LocalPath, err)
	}
	if err := put(); err != nil {
		_ = fsbound.UnlinkIn(dir, w.File)
		return err
	}
	return nil
}

func writeNewAttachment(dir *os.File, name string, data []byte) error {
	file, err := fsbound.CreateNewFileIn(dir, name, 0o644)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err = errors.Join(err, file.Close()); err != nil {
		_ = fsbound.UnlinkIn(dir, name)
	}
	return err
}
