package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/remoterollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type codexCacheTranscripts struct {
	ports.TranscriptAccess
	mode   ports.Mode
	reader *remoterollout.Reader
}

func (a codexCacheTranscripts) RemoteCodexRolloutRead(ctx context.Context, run ports.RunID, bot ports.BotID, session ports.SessionID, offset *uint64, capBytes uint64) (*ports.RemoteRollout, bool, error) {
	if a.mode != ports.ModeLive || a.reader == nil {
		return a.TranscriptAccess.RemoteCodexRolloutRead(ctx, run, bot, session, offset, capBytes)
	}
	return a.reader.Read(ctx, run, bot, session, offset, capBytes)
}
