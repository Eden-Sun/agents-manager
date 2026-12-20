//go:build unix

package localfs

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

func mkdirAllPlatform(path string, perm fs.FileMode) error {
	return os.MkdirAll(path, perm.Perm())
}

func resolvePath(path string) (string, error) { return filepath.EvalSymlinks(path) }

func EnsureDataDir(path string) error {
	return os.MkdirAll(path, 0o700)
}

func writeAtomicPlatform(ctx context.Context, path string, data []byte, mode fs.FileMode, beforeRename func() error) error {
	dir := filepath.Dir(path)
	tmp, f, err := createTemp(dir, filepath.Base(path))
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(mode.Perm()); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	committed = true
	syncDir(dir)
	return nil
}

func createTemp(dir, name string) (string, *os.File, error) {
	for range createAttempts {
		tmp := filepath.Join(dir, fmt.Sprintf(".%s.am-tmp.%d.%d", name, os.Getpid(), seq.Add(1)))
		f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return tmp, f, nil
		}
		if !os.IsExist(err) {
			return "", nil, err
		}
	}
	return "", nil, &fs.PathError{Op: "createtemp", Path: dir, Err: fs.ErrExist}
}

func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}
