package transcript

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func queryOne(ctx context.Context, q db.CoreConn, query string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	return true, rows.Scan(db.StrictDests(dest...)...)
}

type RunRow struct {
	ID                   string
	BotID                string
	State                string
	Adopted              int64
	PaneID               *string
	AgentName            *string
	HerdrSession         *string
	NativeSessionID      *string
	TranscriptPath       *string
	StartedAt            string
	RuntimeIdentity      *string
	TranscriptBaselineAt *string
	ResumeSessionID      *string
}

type BotRow struct {
	ID          string
	Name        string
	Kind        string
	InjectHooks int64
	Cwd         *string
	ProjectID   string
	Identity    *string
	ManagedBy   string
	Model       *string
	Effort      *string
}

type TurnRow struct {
	ID             string
	RunID          *string
	Status         string
	Origin         string
	PromptText     *string
	NativeTurnID   *string
	ConversationID string
}

func RunByID(ctx context.Context, q db.CoreConn, id string) (RunRow, bool, error) {
	var r RunRow
	ok, err := queryOne(ctx, q, `SELECT id, bot_id, state, adopted, pane_id, agent_name, herdr_session, native_session_id,
		transcript_path, started_at, runtime_identity, transcript_baseline_at, resume_session_id FROM runs WHERE id = ?`, []any{id},
		&r.ID, &r.BotID, &r.State, &r.Adopted, &r.PaneID, &r.AgentName, &r.HerdrSession, &r.NativeSessionID,
		&r.TranscriptPath, &r.StartedAt, &r.RuntimeIdentity, &r.TranscriptBaselineAt, &r.ResumeSessionID)
	return r, ok, err
}

func BotByID(ctx context.Context, q db.CoreConn, id string) (BotRow, bool, error) {
	var b BotRow
	ok, err := queryOne(ctx, q, `SELECT id, name, kind, inject_hooks, cwd, project_id, identity, managed_by, model, effort
		FROM bots WHERE id = ?`, []any{id},
		&b.ID, &b.Name, &b.Kind, &b.InjectHooks, &b.Cwd, &b.ProjectID, &b.Identity, &b.ManagedBy, &b.Model, &b.Effort)
	return b, ok, err
}

func TurnByID(ctx context.Context, q db.CoreConn, id string) (TurnRow, bool, error) {
	var t TurnRow
	ok, err := queryOne(ctx, q, `SELECT id, run_id, status, origin, prompt_text, native_turn_id, conversation_id
		FROM turns WHERE id = ?`, []any{id}, &t.ID, &t.RunID, &t.Status, &t.Origin, &t.PromptText, &t.NativeTurnID, &t.ConversationID)
	return t, ok, err
}
