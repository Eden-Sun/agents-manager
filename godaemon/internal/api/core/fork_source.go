package core

import (
	"context"
	"os"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
)

const sourceTranscriptSQL = `SELECT transcript_path FROM runs
          WHERE bot_id = ? AND native_session_id = ? AND transcript_path IS NOT NULL AND transcript_path != ''
          ORDER BY started_at DESC, rowid DESC LIMIT 1`

type HandedOffRefuser func(ctx context.Context, botID string) error

func RefuseForkSource(ctx context.Context, source *db.Bot, handedOff HandedOffRefuser) error {
	if source.ManagedBy == "child" {
		return conflict("fork_child", map[string]any{"message": "子 agent 不能 fork：它的 pane 與帳號環境是母 agent 開的。請 fork 它的母 bot。"})
	}
	if err := lcaux.RefuseDefaultSession(*source); err != nil {
		return err
	}
	return handedOff(ctx, source.ID)
}

func RefuseForkSession(ctx context.Context, s *db.CoreStore, source *db.Bot, sessionID string, transcript *string) error {
	if _, why := start.ForkArgsByKind(source.Kind, sessionID); why != "" {
		return conflict(why, map[string]any{"kind": source.Kind})
	}
	project, err := projectByID(ctx, s, source.ProjectID)
	if err != nil {
		return up(err)
	}
	if project == nil {
		return notFound("project")
	}
	if path, ok := trimmedNonEmpty(transcript); ok && project.Host == localHost {
		if _, err := os.Stat(path); err != nil {
			return conflict("transcript_missing", map[string]any{"session_id": sessionID, "transcript_path": path})
		}
	}
	if kinds.Harness(source.Kind) != "claude" {
		return nil
	}
	recorded, found, err := queryOne(ctx, s, sourceTranscriptSQL, source.ID, sessionID)
	if err != nil {
		return up(err)
	}
	if !found || strings.TrimSpace(recorded.String) == "" {
		return conflict("no_source_transcript", map[string]any{"session_id": sessionID,
			"message": source.Name + " 的對話檔位置沒有記下來，fork 無法確認新身份底下找得到這段對話，所以不建立。"})
	}
	return nil
}
