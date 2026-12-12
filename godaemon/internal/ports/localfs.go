package ports

import (
	"context"
	"io"
	"io/fs"
)

type FileTime struct {
	Sec  int64
	Nsec int64
}

type FileInstance struct {
	Known bool
	Dev   uint64
	Ino   uint64
}

type FileStat struct {
	Len      int64
	Mode     fs.FileMode
	Instance FileInstance
	Mtime    FileTime
	Ctime    FileTime
}

type FileHandle interface {
	ReadAt(ctx context.Context, offset int64, n int) ([]byte, error)
	Stat(ctx context.Context) (FileStat, error)
	Close() error
}

type AppendHandle interface {
	FileHandle
	Append(ctx context.Context, data []byte) error
	Sync(ctx context.Context) error
}

type LocalFS interface {
	ModeMarker
	ReadFile(ctx context.Context, path string, maxBytes int64) ([]byte, error)
	ReadDir(ctx context.Context, path string) ([]fs.DirEntry, error)
	Stat(ctx context.Context, path string) (fs.FileInfo, error)
	Lstat(ctx context.Context, path string) (fs.FileInfo, error)
	OpenRegular(ctx context.Context, path string) (FileHandle, error)
	OpenFollow(ctx context.Context, path string) (FileHandle, error)
	StatIdentity(ctx context.Context, path string) (FileStat, error)
	Readlink(ctx context.Context, path string) (string, error)
	Canonicalize(ctx context.Context, path string) (string, error)
	Chmod(ctx context.Context, path string, mode fs.FileMode) error
	MkdirAll(ctx context.Context, path string, perm fs.FileMode) error
	Rename(ctx context.Context, oldPath, newPath string) error
	WriteFileAtomic(ctx context.Context, path string, data []byte, mode fs.FileMode) error
	WriteFileAtomicChecked(ctx context.Context, path string, data []byte, mode fs.FileMode, beforeRename func() error) error
	Remove(ctx context.Context, path string) error
	OpenAppendPrivate(ctx context.Context, path string) (AppendHandle, error)
	LockExclusive(ctx context.Context, path string) (io.Closer, error)
}
