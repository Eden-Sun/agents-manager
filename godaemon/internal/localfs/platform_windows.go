//go:build windows

package localfs

import (
	"io/fs"
	"os"
)

func mkdirAllPlatform(path string, perm fs.FileMode) error {
	if perm&0o077 != 0 {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		return os.MkdirAll(path, perm)
	}
	return privateDirWin(path, looseTighten)
}

func stripVerbatimPath(path string) string {
	return stripVerbatim(path)
}
