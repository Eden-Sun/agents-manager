package promptcache

import (
	"context"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const localHost = "local"

type LineageTokens interface {
	RecordRolloutTokens(ctx context.Context, botID, sessionID string, total CodexTotalUsage, contextTokens int64) error
}

type CompactSizes interface {
	SettleAfter(ctx context.Context, botID string, after int64) error
}

type Refresher struct {
	Store    *Store
	BotHost  func(ctx context.Context, botID string) (string, error)
	Rollouts ports.TranscriptAccess
	Files    ports.LocalFS
	Lineage  LineageTokens
	Sizes    CompactSizes
	Events   ports.EventSink
	Resumed  bool
}

func (r Refresher) RefreshCodex(ctx context.Context, runID, botID string, nativeSessionID *string) {
	if nativeSessionID == nil {
		return
	}
	session := strings.TrimSpace(*nativeSessionID)
	if session == "" {
		return
	}
	host, err := r.BotHost(ctx, botID)
	if err != nil {
		return
	}
	dropped := r.Store.follow(runID, session, r.Resumed)
	var changed bool
	var totals *SyncTotals
	if host == localHost {
		changed, totals = r.Store.RefreshLocal(ctx, r.Files, runID, session, func(ctx context.Context) (string, bool) {
			path, ok, err := r.Rollouts.LocalCodexRolloutPath(ctx, ports.BotID(botID), ports.SessionID(session))
			return path, ok && err == nil
		})
	} else {
		changed, totals = r.Store.RefreshRemote(ctx, runID, session, func(ctx context.Context, offset *uint64, capBytes uint64) (ports.RemoteRollout, bool) {
			chunk, ok, err := r.Rollouts.RemoteCodexRolloutRead(ctx, ports.RunID(runID), ports.BotID(botID), ports.SessionID(session), offset, capBytes)
			if !ok || err != nil || chunk == nil {
				return ports.RemoteRollout{}, false
			}
			return *chunk, true
		})
	}
	if after, ok := r.Store.TakeCompactAfter(runID); ok && r.Sizes != nil {
		if err := r.Sizes.SettleAfter(ctx, botID, after); err != nil {
			slog.Warn("prompt cache：壓縮後 context 回寫失敗", "bot_id", botID, "error", err)
		}
	}
	if totals != nil && totals.Context != nil && !r.Resumed {
		if err := r.Lineage.RecordRolloutTokens(ctx, botID, session, totals.Total, *totals.Context); err != nil {
			slog.Warn("prompt cache：lineage token 回寫失敗", "bot_id", botID, "error", err)
		}
	}
	if changed || dropped {
		if err := r.Events.BotStatusChanged(ctx, ports.BotID(botID)); err != nil {
			slog.Warn("prompt cache：bot_status 發送失敗", "bot_id", botID, "error", err)
		}
	}
}
