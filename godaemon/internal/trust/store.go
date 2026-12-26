package trust

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sync"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const localRaceAttempts = 3

var storeLock sync.Mutex

type Merge func(existing string) (next string, changed bool, err error)

func Canonical(ctx context.Context, files ports.LocalFS, path string) string {
	if real, err := files.Canonicalize(ctx, path); err == nil {
		return real
	}
	return path
}

func resolveSymlink(ctx context.Context, files ports.LocalFS, path string) string {
	if real, err := files.Canonicalize(ctx, path); err == nil {
		return real
	}
	dest, err := files.Readlink(ctx, path)
	switch {
	case err != nil:
		return path
	case filepath.IsAbs(dest):
		return dest
	}
	return filepath.Join(filepath.Dir(path), dest)
}

func readStore(ctx context.Context, files ports.LocalFS, path string) (string, error) {
	raw, err := files.ReadFile(ctx, path, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err == nil && !utf8.Valid(raw) {
		err = errors.New("stream did not contain valid UTF-8")
	}
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", path, err)
	}
	return string(raw), nil
}

var errStoreChanged = errors.New("trust store changed")

func writeStore(ctx context.Context, files ports.LocalFS, path, existing, text string) error {
	if err := files.MkdirAll(ctx, filepath.Dir(path), 0o700); err != nil {
		return err
	}
	mode := fs.FileMode(0o600)
	st, err := files.Stat(ctx, path)
	switch {
	case err == nil:
		mode = st.Mode().Perm()
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("writing %s: %w", path, err)
	}
	if err := files.WriteFileAtomicChecked(ctx, path, []byte(text), mode, func() error {
		again, err := readStore(ctx, files, path)
		if err != nil {
			return err
		}
		if again != existing {
			return errStoreChanged
		}
		return nil
	}); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}

func UpdateFile(ctx context.Context, files ports.LocalFS, path string, merge Merge) (bool, error) {
	storeLock.Lock()
	defer storeLock.Unlock()
	target := resolveSymlink(ctx, files, path)
	for range localRaceAttempts {
		existing, err := readStore(ctx, files, target)
		if err != nil {
			return false, err
		}
		next, changed, err := merge(existing)
		if err != nil || !changed {
			return false, err
		}
		err = writeStore(ctx, files, target, existing, next)
		if errors.Is(err, errStoreChanged) {
			continue
		}
		if err != nil {
			return false, err
		}
		return true, nil
	}
	return false, fmt.Errorf("%s kept changing while updating it", path)
}

func EnsureClaudeOnboarded(ctx context.Context, files ports.LocalFS, dir string) bool {
	changed, err := UpdateFile(ctx, files, filepath.Join(dir, ".claude.json"), OnboardedMerge)
	return err == nil && changed
}
