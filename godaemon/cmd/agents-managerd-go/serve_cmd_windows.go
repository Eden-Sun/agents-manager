//go:build windows

package main

import "github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"

func ensureDataDirPlatform(dir string) error {
	return localfs.EnsureDataDir(dir)
}
