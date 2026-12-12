package main

import (
	"context"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

func (c *core) installLocalSharePrompt(bot string, data []byte) (string, error) {
	ctx := context.Background()
	dir, err := c.rt.RuntimeMeta.BotDir(bot)
	if err != nil {
		return "", err
	}
	files := c.rt.LocalFS
	if err := files.MkdirAll(ctx, dir, 0o700); err != nil {
		return "", err
	}
	st, err := files.Stat(ctx, dir)
	if err != nil {
		return "", err
	}
	if st.Mode().Perm()&0o077 != 0 {
		if err := files.Chmod(ctx, dir, 0o700); err != nil {
			return "", err
		}
	}
	path := filepath.Join(dir, admin.PromptFile)
	return path, files.WriteFileAtomic(ctx, path, data, 0o600)
}
