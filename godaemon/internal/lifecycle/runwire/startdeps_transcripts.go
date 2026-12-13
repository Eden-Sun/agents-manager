package runwire

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rewind"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptstage"
)

type StagedTranscripts struct {
	Store *db.CoreStore
	Allow func(path string) error
}

var _ start.Transcripts = StagedTranscripts{}

func (t StagedTranscripts) StageLocal(_ context.Context, botName, transcript, newProjects string) string {
	return transcriptstage.Stager{Allow: t.Allow}.SwitchIdentity(botName, transcript, newProjects)
}

func (StagedTranscripts) HasClaudeShape(path string) bool {
	return transcriptstage.HasClaudeShape(path)
}

func (t StagedTranscripts) RewindAnchor(ctx context.Context, session string) {
	var path string
	found := false
	err := t.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT transcript_path FROM rewind_anchors WHERE session_id = ?", session)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			if err := rows.Scan(db.StrictDests(&path)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		slog.Warn("rewind anchor: the anchor row is unreadable", "session", session, "error", err)
		return
	}
	if !found {
		return
	}
	if t.Allow == nil {
		slog.Warn("rewind anchor not restored", "session", session, "error", ErrNotWired)
		return
	}
	if err := t.Allow(path); err != nil {
		slog.Warn("rewind anchor not restored", "session", session, "error", err)
		return
	}
	rewind.AnchorEnsure(ctx, t.Store, session)
}
