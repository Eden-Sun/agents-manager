package botops

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/bottrash"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type Files struct {
	DataDir string
	Home    string
	BotDir  func(botID string) (string, error)
	Allow   func(path string) error
}

func (f Files) wired() bool { return f.DataDir != "" && f.BotDir != nil && f.Allow != nil }

func (f Files) restore(ctx context.Context, store *db.CoreStore, id string) {
	if dir, err := f.BotDir(id); err == nil {
		f.restoreKind(id, "", dir, "bot config dir")
	}
	f.restoreKind(id, bottrash.Attachments, bottrash.AttachmentsDir(f.DataDir, id), "bot attachments")
	ws, err := core.RestrictedWorkspace(ctx, store, id)
	if err != nil || ws == nil {
		return
	}
	path, ok := core.ValidateWorkspacePath(f.DataDir, *ws, f.Home)
	if !ok {
		return
	}
	if err := f.Allow(path); err != nil {
		slog.Warn("restricted share workspace was not restored: this daemon may not write there", "bot", id, "dir", path, "error", err)
		return
	}
	if restored, err := f.restoreKind(id, bottrash.ShareWorkspace, path, "restricted share workspace"); restored || err != nil {
		return
	}
	recreateWorkspace(id, path)
}

func (f Files) restoreKind(id, kind, dir, what string) (bool, error) {
	from, restored, err := bottrash.RestoreKind(f.DataDir, id, kind, dir)
	switch {
	case err != nil:
		slog.Warn("could not restore "+what+" from bots-trash", "bot", id, "error", err)
	case restored:
		slog.Info("restored "+what+" from bots-trash", "bot", id, "from", from, "to", dir)
	}
	return restored, err
}

func recreateWorkspace(id, path string) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(path, 0o700); err != nil {
			slog.Warn("could not recreate clean share workspace folder", "bot", id, "dir", path, "error", err)
		}
	}
	if st, err := os.Stat(path); err != nil || !st.IsDir() {
		return
	}
	if inbox, err := core.EnsureInbox(path); err == nil {
		_ = inbox.Close()
	}
	slog.Warn("restricted share workspace expired or evicted from trash; recreated clean workspace", "bot", id, "dir", path)
}
