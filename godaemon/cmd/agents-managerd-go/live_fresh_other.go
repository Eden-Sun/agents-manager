//go:build !windows

package main

import (
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func ensureLiveDataDir(string) error { return nil }

func liveConfigInfo(dataDir string) (os.FileInfo, bool, error) {
	info, err := os.Stat(config.PathIn(dataDir))
	if err != nil {
		return nil, false, err
	}
	return info, false, nil
}
