package main

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func ensureLiveDataDir(dataDir string) error {
	return localfs.EnsureDataDir(dataDir)
}

func liveConfigInfo(dataDir string) (os.FileInfo, bool, error) {
	info, err := os.Stat(config.PathIn(dataDir))
	if errors.Is(err, fs.ErrNotExist) {
		if err := config.CreateDefaultIfMissing(context.Background(), config.PathIn(dataDir), localfs.New()); err != nil {
			return nil, false, err
		}
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	return info, false, nil
}
