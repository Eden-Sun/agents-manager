//go:build !unix

package misc

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func validEntryName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') || strings.ContainsRune(name, '\x00') {
		return errors.New("invalid directory entry name")
	}
	return nil
}

type boundEntry struct {
	name      string
	isDir     bool
	isSymlink bool
}

func openBoundDir(base string, components []string) (*os.File, error) {
	p := filepath.Join(append([]string{base}, components...)...)
	return os.Open(p)
}

func openBoundFile(base string, components []string) (*os.File, error) {
	p := filepath.Join(append([]string{base}, components...)...)
	return os.Open(p)
}

func readDirBoundWhile(dir *os.File, visit func(boundEntry) bool) (bool, error) {
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		isSymlink := entry.Type()&os.ModeSymlink != 0
		if !visit(boundEntry{name: entry.Name(), isDir: entry.IsDir(), isSymlink: isSymlink}) {
			return false, nil
		}
	}
	return true, nil
}

func entryFollowsToDir(dir *os.File, name string) bool {
	st, err := os.Stat(filepath.Join(dir.Name(), name))
	return err == nil && st.IsDir()
}

func hasGitEntry(dir *os.File, name string) bool {
	_, err := os.Lstat(filepath.Join(dir.Name(), name, ".git"))
	return err == nil
}

func makeNewDirIn(dir *os.File, name string) error {
	if err := validEntryName(name); err != nil {
		return err
	}
	return os.Mkdir(filepath.Join(dir.Name(), name), 0o755)
}

func isAlreadyExists(err error) bool {
	return os.IsExist(err)
}

func symlinkLoopErr() error {
	return errors.New("too many levels of symbolic links")
}
