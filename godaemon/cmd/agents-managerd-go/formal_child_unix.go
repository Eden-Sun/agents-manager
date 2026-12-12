//go:build unix

package main

import (
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
)

func formalForwardedSocket(dataDir, host string) (string, error) {
	dir, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return "", err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	root := fmt.Sprintf("/tmp/agents-manager-%d", os.Geteuid())
	def, err := filepath.EvalSymlinks(defaultDataDir())
	if err != nil || dir != def {
		h := fnv.New64a()
		_, _ = h.Write([]byte(dir))
		root += fmt.Sprintf("-%016x", h.Sum64())
	}
	fd, err := fsbound.OpenBoundDir("/tmp", []string{filepath.Base(root)}, nil)
	if err != nil {
		return "", err
	}
	defer fd.Close()
	info, err := fd.Stat()
	if err != nil {
		return "", err
	}
	uid, err := fsbound.UIDOf(fd)
	if err != nil || uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("untrusted herdr socket directory")
	}
	socket := filepath.Join(root, host+".sock")
	leaf, err := os.Lstat(socket)
	if err != nil {
		return "", err
	}
	if leaf.Mode()&os.ModeSocket == 0 {
		return "", errors.New("invalid herdr socket")
	}
	return socket, nil
}
