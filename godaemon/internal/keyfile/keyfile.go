package keyfile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const maxKeyBytes = 1 << 20

type Store struct {
	Files  ports.LocalFS
	Config ports.ConfigReader
}

func (s Store) ClaudeKeyFile(ctx context.Context) string {
	snap, err := s.Config.Snapshot(ctx)
	if err != nil {
		return ""
	}
	return snap.ClaudeAPI.KeyFile
}

func (s Store) ReadKey(ctx context.Context, path string) (string, error) {
	if path == "" {
		return "", errors.New("key_file 未設定")
	}
	path = config.ExpandHome(path, os.Getenv("HOME"))
	info, err := s.Files.Stat(ctx, path)
	if err != nil {
		return "", fmt.Errorf("key file unreadable: %w", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("key file is readable by others; chmod 600 it")
	}
	raw, err := s.Files.ReadFile(ctx, path, maxKeyBytes)
	if err != nil {
		return "", fmt.Errorf("key file unreadable: %w", err)
	}
	key := strings.TrimSpace(string(raw))
	if key == "" {
		return "", errors.New("key file is empty")
	}
	return key, nil
}
