//go:build windows

package localfs

import "io/fs"

func mkdirAllPlatform(path string, perm fs.FileMode) error {
	return privateDirWin(path, looseTighten)
}

func stripVerbatimPath(path string) string {
	return stripVerbatim(path)
}
