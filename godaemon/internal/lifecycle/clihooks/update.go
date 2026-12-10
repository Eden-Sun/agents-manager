package clihooks

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"path/filepath"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	localRaceAttempts = 3
	maxConfigBytes    = 64 << 20
)

var storeLock sync.Mutex

type MergeFunc func(existing string) (next string, changed bool, err error)

func resolveSymlink(ctx context.Context, f ports.LocalFS, path string) string {
	if p, err := f.Canonicalize(ctx, path); err == nil {
		return p
	}
	dest, err := f.Readlink(ctx, path)
	if err != nil {
		return path
	}
	if filepath.IsAbs(dest) {
		return dest
	}
	return filepath.Join(filepath.Dir(path), dest)
}

func readStore(ctx context.Context, f ports.LocalFS, path string) (string, error) {
	b, err := f.ReadFile(ctx, path, maxConfigBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", errors.New("reading " + path + ": " + err.Error())
	}
	return string(b), nil
}

func preservedMode(ctx context.Context, f ports.LocalFS, path string) fs.FileMode {
	if st, err := f.Stat(ctx, path); err == nil {
		return st.Mode().Perm()
	}
	return 0o600
}

func UpdateFile(ctx context.Context, f ports.LocalFS, store string, merge MergeFunc) (bool, error) {
	storeLock.Lock()
	defer storeLock.Unlock()
	target := resolveSymlink(ctx, f, store)
	for range localRaceAttempts {
		existing, err := readStore(ctx, f, target)
		if err != nil {
			return false, err
		}
		next, changed, err := merge(existing)
		if err != nil {
			return false, err
		}
		if !changed {
			return false, nil
		}
		again, err := readStore(ctx, f, target)
		if err != nil {
			return false, err
		}
		if again != existing {
			continue
		}
		if err := f.MkdirAll(ctx, filepath.Dir(target), 0o700); err != nil {
			return false, err
		}
		if err := f.WriteFileAtomic(ctx, target, []byte(next), preservedMode(ctx, f, target)); err != nil {
			return false, errors.New("writing " + target + ": " + err.Error())
		}
		return true, nil
	}
	return false, errors.New(store + " kept changing while updating it")
}

func WriteAtomic(ctx context.Context, f ports.LocalFS, path, content string, mode fs.FileMode) error {
	if err := f.MkdirAll(ctx, filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return f.WriteFileAtomic(ctx, path, []byte(content), mode)
}

func isFile(ctx context.Context, f ports.LocalFS, path string) bool {
	st, err := f.Stat(ctx, path)
	return err == nil && st.Mode().IsRegular()
}

func logChanged(changed bool, msg string, args ...any) {
	if changed {
		slog.Info(msg, args...)
	}
}
