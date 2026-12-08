package ports

import (
	"context"
	"io/fs"
)

type LocalFS interface {
	ModeMarker
	ReadFile(ctx context.Context, path string, maxBytes int64) ([]byte, error)
	ReadDir(ctx context.Context, path string) ([]fs.DirEntry, error)
	Stat(ctx context.Context, path string) (fs.FileInfo, error)
	Lstat(ctx context.Context, path string) (fs.FileInfo, error)
	Readlink(ctx context.Context, path string) (string, error)
	Chmod(ctx context.Context, path string, mode fs.FileMode) error
	Rename(ctx context.Context, oldPath, newPath string) error
	WriteFileAtomic(ctx context.Context, path string, data []byte, mode fs.FileMode) error
	Remove(ctx context.Context, path string) error
}
