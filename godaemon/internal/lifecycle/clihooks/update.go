package clihooks

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"path/filepath"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/trust"
)

type MergeFunc func(existing string) (next string, changed bool, err error)

func readText(ctx context.Context, f ports.LocalFS, path string) (string, error) {
	b, err := f.ReadFile(ctx, path, 0)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(b) {
		return "", errors.New(path + ": stream did not contain valid UTF-8")
	}
	return string(b), nil
}

func createPrivateDir(ctx context.Context, f ports.LocalFS, dir string) error {
	if err := f.MkdirAll(ctx, dir, 0o700); err != nil {
		return err
	}
	if st, err := f.Stat(ctx, dir); err == nil && st.Mode().Perm()&0o077 != 0 {
		return f.Chmod(ctx, dir, 0o700)
	}
	return nil
}

func UpdateFile(ctx context.Context, f ports.LocalFS, store string, merge MergeFunc) (bool, error) {
	return trust.UpdateFile(ctx, f, store, trust.Merge(merge))
}

func WriteAtomic(ctx context.Context, f ports.LocalFS, path, content string, mode fs.FileMode) error {
	if err := createPrivateDir(ctx, f, filepath.Dir(path)); err != nil {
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
