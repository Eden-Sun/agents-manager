package observewire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

type RemoteRolloutFunc func(ctx context.Context, runID ports.RunID, botID ports.BotID, session ports.SessionID, offset *uint64, capBytes uint64) (*ports.RemoteRollout, bool, error)

type transcriptAccess struct {
	mode          ports.Mode
	roots         RootDeps
	remoteRollout RemoteRolloutFunc
}

func NewTranscriptAccess(mode ports.Mode, roots RootDeps) ports.TranscriptAccess {
	return transcriptAccess{mode: mode, roots: roots}
}

func WithRemoteRollout(base ports.TranscriptAccess, fn RemoteRolloutFunc) ports.TranscriptAccess {
	t, ok := base.(transcriptAccess)
	if !ok || t.mode != ports.ModeLive {
		return base
	}
	t.remoteRollout = fn
	return t
}

func (a transcriptAccess) PortMode() ports.Mode { return a.mode }

func (a transcriptAccess) LocalCodexRolloutPath(ctx context.Context, bot ports.BotID, session ports.SessionID) (string, bool, error) {
	var row *db.Bot
	err := a.roots.Store.Read(func(q db.CoreConn) (err error) {
		row, err = db.Fetch[db.Bot](ctx, q, string(bot))
		return err
	})
	if err != nil || row == nil {
		return "", false, nil
	}
	home, ok := a.roots.CodexHome(ctx, *row)
	if !ok {
		return "", false, nil
	}
	path, ok := transcriptread.CodexSessionLog(ctx, a.roots.Files, home, string(session))
	return path, ok, nil
}

func (a transcriptAccess) RemoteCodexRolloutRead(ctx context.Context, runID ports.RunID, botID ports.BotID, session ports.SessionID, offset *uint64, capBytes uint64) (*ports.RemoteRollout, bool, error) {
	if a.mode != ports.ModeLive || a.remoteRollout == nil {
		return nil, false, ports.NewPortError(ports.PortUnavailable, "remote codex rollout read is not ported to Go yet (runners/codex_async_question_remote)")
	}
	return a.remoteRollout(ctx, runID, botID, session, offset, capBytes)
}

func (a transcriptAccess) ReadSessionTranscript(context.Context, ports.BotID, string, ports.SessionID, *uint64, uint64) (*ports.TranscriptChunk, bool, error) {
	return nil, false, ports.NewPortError(ports.PortUnavailable, "session transcript read has no Rust counterpart to port")
}
