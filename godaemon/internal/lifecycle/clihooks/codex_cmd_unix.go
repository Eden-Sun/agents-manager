//go:build unix

package clihooks

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func LocalStopCommand(dataDir string) string {
	return hosts.SHQuote(filepath.Join(dataDir, CodexHookSH))
}

func localGuardCommand(dataDir string) string {
	return codexhook.GuardLocalCommand(dataDir)
}

func (c Codex) writeLocalDispatcher(ctx context.Context) error {
	if err := WriteAtomic(ctx, c.FS, filepath.Join(c.DataDir, CodexHookSH), LocalDispatchSH(c.DataDir, c.Instance), 0o700); err != nil {
		return errors.New("writing local codex dispatcher: " + err.Error())
	}
	return nil
}
