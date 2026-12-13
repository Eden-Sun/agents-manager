package stop

import (
	"context"
	"log/slog"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type TrashKind string

const (
	TrashBotDir         TrashKind = ""
	TrashAttachments    TrashKind = "attachments"
	TrashShareWorkspace TrashKind = "share_workspace"
)

type Trash interface {
	MoveIn(ctx context.Context, bot ports.BotID, kind TrashKind, path string) (to string, moved bool, err error)
	AttachmentsDir(bot ports.BotID) string
	BotDir(bot ports.BotID) (string, error)
	HandedOffTo(ctx context.Context, bot ports.BotID) (*string, error)
	ValidateWorkspace(ctx context.Context, workspace string) (string, bool)
	GC(ctx context.Context)
	IsSharedHost(ctx context.Context, host ports.HostID) bool
	RecordRemotePurge(ctx context.Context, bot ports.BotID, host ports.HostID, ok bool, reason string)
}

type Purger struct {
	Store    *db.CoreStore
	FS       ports.LocalFS
	Trash    Trash
	DataDir  string
	Remote   RemoteHosts
	Exec     ports.HostExecPort
	Clock    ports.Clock
	Instance string
}

func (p *Purger) idle(ctx context.Context, bot ports.BotID) bool {
	if to, err := p.Trash.HandedOffTo(ctx, bot); err != nil || to != nil {
		return false
	}
	var run *db.Run
	err := p.Store.Read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(ctx, q, bot)
		return err
	})
	if err != nil {
		slog.Warn("could not read whether a deleted bot still has a live run; leaving its directory for the next start", "bot", bot, "error", err)
	}
	return err == nil && run == nil
}

func (p *Purger) moveWorkspace(ctx context.Context, bot ports.BotID, workspace string) bool {
	path, ok := p.Trash.ValidateWorkspace(ctx, workspace)
	if !ok {
		return false
	}
	_, moved, err := p.Trash.MoveIn(ctx, bot, TrashShareWorkspace, path)
	if err != nil {
		slog.Warn("could not move restricted share workspace to bots-trash", "bot", bot, "dir", path, "error", err)
	}
	return moved
}

func (p *Purger) PurgeDeletedBotDirs(ctx context.Context) int {
	removed := 0
	root := filepath.Join(p.DataDir, "bots")
	entries, err := p.FS.ReadDir(ctx, root)
	if err != nil {
		entries = nil
	}
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		if info, err := p.FS.Stat(ctx, path); err != nil || !info.IsDir() {
			continue
		}
		id := entry.Name()
		var bot *db.Bot
		if err := p.Store.Read(func(q db.CoreConn) (err error) {
			bot, err = db.Fetch[db.Bot](ctx, q, id)
			return err
		}); err != nil {
			slog.Warn("could not read whether a bots/<id>/ directory's bot is deleted; leaving it for the next start", "bot", id, "error", err)
			continue
		}
		if bot == nil || bot.DeletedAt == nil || !p.idle(ctx, id) {
			continue
		}
		if _, _, err := p.Trash.MoveIn(ctx, id, TrashBotDir, path); err != nil {
			slog.Warn("could not move a deleted bot's directory to bots-trash", "dir", path, "error", err)
			continue
		}
		removed++
	}
	var restricted [][2]string
	err = p.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT s.bot_id, s.workspace FROM shared_bots s JOIN bots b ON b.id = s.bot_id JOIN projects p ON p.id = b.project_id WHERE b.deleted_at IS NOT NULL AND s.profile = 'restricted' AND p.host = 'local'")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row [2]string
			if err := rows.Scan(db.StrictDests(&row[0], &row[1])...); err != nil {
				return err
			}
			restricted = append(restricted, row)
		}
		return rows.Err()
	})
	if err != nil {
		restricted = nil
	}
	for _, row := range restricted {
		if p.idle(ctx, row[0]) && p.moveWorkspace(ctx, row[0], row[1]) {
			removed++
		}
	}
	p.Trash.GC(ctx)
	return removed
}

func (p *Purger) PurgeBotDir(ctx context.Context, bot ports.BotID, host ports.HostID) bool {
	if !ports.ValidID(bot) {
		slog.Warn("invalid bot id; bot config dir left in place", "host", host, "bot", bot)
		return false
	}
	if to, err := p.Trash.HandedOffTo(ctx, bot); err != nil || to != nil {
		slog.Info("bot of a handed-off project (or unreadable); bot config dir left in place", "host", host, "bot", bot)
		return false
	}
	attachments := p.Trash.AttachmentsDir(bot)
	if _, _, err := p.Trash.MoveIn(ctx, bot, TrashAttachments, attachments); err != nil {
		slog.Warn("could not move bot attachments to bots-trash", "bot", bot, "dir", attachments, "error", err)
	}
	if host == localHost {
		var workspace *string
		err := p.Store.Read(func(q db.CoreConn) (err error) {
			workspace, err = db.CagedWorkspace(ctx, q, bot)
			return err
		})
		if err == nil && workspace != nil {
			p.moveWorkspace(ctx, bot, *workspace)
		}
		dir, err := p.Trash.BotDir(bot)
		if err != nil {
			return false
		}
		if _, _, err := p.Trash.MoveIn(ctx, bot, TrashBotDir, dir); err != nil {
			slog.Warn("could not move bot config dir to bots-trash", "dir", dir, "error", err)
			p.removeMuseStartFiles(ctx, bot, dir)
			return false
		}
		return true
	}
	if p.Trash.IsSharedHost(ctx, host) {
		slog.Info("shared-session host; remote bot dir left in place", "host", host, "bot", bot)
		return false
	}
	fence, err := p.Remote.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		slog.Warn("unknown host; remote bot dir left in place", "host", host, "bot", bot)
		p.Trash.RecordRemotePurge(ctx, bot, host, false, "unknown host")
		return false
	}
	if err := p.moveRemoteBotDir(ctx, *fence, bot); err != nil {
		slog.Warn("could not move remote bot config dir to bots-trash", "host", host, "bot", bot, "error", err)
		p.Trash.RecordRemotePurge(ctx, bot, host, false, err.Error())
		return false
	}
	p.Trash.RecordRemotePurge(ctx, bot, host, true, "")
	return true
}
