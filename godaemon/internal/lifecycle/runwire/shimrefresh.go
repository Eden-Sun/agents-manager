package runwire

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	StepShimRefresh = 150
	shimStaleKind   = "bot_shim_stale"
	shimStaleAction = "這顆 bot 手上還是舊 shim（舊 cargo shim ＝ 工作不會被轉到外部編譯主機，還可能跟 build shim 互相當成真 cargo 而卡住）：修好那個檔案的權限／磁碟，下一次 daemon 重啟會再換一次；急的話重啟這顆 bot 的 pane 也會重寫"

	expertBotSQL = "SELECT EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id WHERE b.id=? AND p.mode='expert' AND b.deleted_at IS NULL AND p.deleted_at IS NULL)"
)

func (b *Base) RefreshShims(ctx context.Context) error {
	out := herdrshim.RefreshAll(ctx, b.RT.LocalFS, b.DataDir)
	if len(out.Changed) == 0 {
		slog.Debug("every bot shim is already the version this binary carries")
	} else {
		slog.Info("refreshed bot shims to this binary's version (no pane restart needed)", "count", len(out.Changed), "shims", out.Changed)
	}
	for _, f := range out.Failed {
		b.reportStaleShim(ctx, f)
	}
	return nil
}

func (b *Base) reportStaleShim(ctx context.Context, f herdrshim.LocalFailure) {
	bot, shim, _ := strings.Cut(f.Who, "/")
	var wanted string
	for _, s := range herdrshim.Shims() {
		if s.Name == shim {
			wanted = s.Content
			break
		}
	}
	hash := baseline.ShortHash([]byte(wanted))
	var expert bool
	if err := b.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, expertBotSQL, bot)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&expert)...); err != nil {
				return err
			}
		}
		return rows.Err()
	}); err != nil {
		slog.Warn("could not tell whether a stale shim belongs to an expert project", "shim", f.Who, "error", err)
		expert = false
	}
	if expert {
		b.pushShimStale(ctx, "expert-shim-stale:"+f.Who, "ops_alert", bot, map[string]any{
			"bot_id": bot, "message": "bot shim 更新失敗，專家模式派工權限可能過期",
		})
	}
	b.pushShimStale(ctx, shimStaleKind+":"+f.Who+":"+hash, shimStaleKind, bot, map[string]any{
		"bot_id":        bot,
		"shim":          shim,
		"path":          filepath.Join(b.DataDir, "bots", bot, "bin", shim),
		"embedded_hash": hash,
		"error":         f.Error,
		"action":        shimStaleAction,
	})
}

func (b *Base) pushShimStale(ctx context.Context, key, kind, bot string, payload map[string]any) {
	if _, _, err := supervisorinbox.PushInbox(ctx, b.Store, key, kind, nil, &bot, nil, payload); err != nil {
		slog.Warn("could not report a stale bot shim", "key", key, "error", err)
	}
}
