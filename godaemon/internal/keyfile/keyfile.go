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
	h, err := s.Files.OpenFollow(ctx, path)
	if err != nil {
		return "", fmt.Errorf("key file unreadable: %w", err)
	}
	defer h.Close()
	st, err := h.Stat(ctx)
	if err != nil {
		return "", fmt.Errorf("key file unreadable: %w", err)
	}
	if runtime.GOOS != "windows" && st.Mode.Perm()&0o077 != 0 {
		return "", errors.New("key file is readable by others; chmod 600 it")
	}
	raw, err := h.ReadAt(ctx, 0, maxKeyBytes+1)
	if err != nil {
		return "", fmt.Errorf("key file unreadable: %w", err)
	}
	if len(raw) > maxKeyBytes {
		return "", errors.New("key file is too large")
	}
	key := strings.TrimSpace(string(raw))
	if key == "" {
		return "", errors.New("key file is empty")
	}
	return key, nil
}
