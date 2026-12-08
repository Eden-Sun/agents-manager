package lineage

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type Fields struct {
	Role              *string
	Kind              *string
	ParentSessionID   *string
	ContextTokens     *int64
	InputTokens       *int64
	CachedInputTokens *int64
	OutputTokens      *int64
	LastAPIAt         *string
	HeadSHA           *string
	Summary           *string
}

type Advanced struct {
	Session Session  `json:"session"`
	Retired *Session `json:"retired"`
	Claim   *Claim   `json:"claim,omitempty"`
}

type Claimed struct {
	Claim      Claim   `json:"claim"`
	Checkpoint Session `json:"checkpoint"`
}

func conflict(reason, key string, value any) *apierr.Error {
	return &apierr.Error{Status: http.StatusConflict, Body: map[string]any{"error": "conflict", "reason": reason, key: value}}
}

func missing(reason string) *apierr.Error {
	return &apierr.Error{Status: http.StatusNotFound, Body: map[string]any{"error": "not_found", "reason": reason}}
}

func errSessionNotFound() *apierr.Error    { return missing("lineage_session_not_found") }
func errCheckpointNotFound() *apierr.Error { return missing("lineage_checkpoint_not_found") }
func errClaimNotFound() *apierr.Error      { return missing("lineage_claim_not_found") }
func errClaimClosed(c Claim) *apierr.Error { return conflict("lineage_claim_closed", "claim", c) }

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func optional[T any](v T, err error) (*T, error) {
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func sessionByID(ctx context.Context, q querier, projectID, sessionID string) (*Session, error) {
	return optional(ScanSession(q.QueryRowContext(ctx, "SELECT "+SessionCols+" FROM lineage_sessions WHERE project_id = ? AND session_id = ?", projectID, sessionID)))
}

func checkpointOf(ctx context.Context, q querier, projectID, line string) (*Session, error) {
	return optional(ScanSession(q.QueryRowContext(ctx, "SELECT "+SessionCols+" FROM lineage_sessions WHERE project_id = ? AND line = ? AND state = 'checkpoint'", projectID, line)))
}

func claimByID(ctx context.Context, q querier, projectID, claimID string) (*Claim, error) {
	return optional(ScanClaim(q.QueryRowContext(ctx, "SELECT "+ClaimCols+" FROM lineage_claims WHERE id = ? AND project_id = ?", claimID, projectID)))
}

func mustSession(ctx context.Context, q querier, projectID, sessionID string) (Session, error) {
	s, err := sessionByID(ctx, q, projectID, sessionID)
	if err != nil {
		return Session{}, err
	}
	if s == nil {
		return Session{}, errSessionNotFound()
	}
	return *s, nil
}

func mustClaim(ctx context.Context, q querier, projectID, claimID string) (Claim, error) {
	c, err := claimByID(ctx, q, projectID, claimID)
	if err != nil {
		return Claim{}, err
	}
	if c == nil {
		return Claim{}, errClaimNotFound()
	}
	return *c, nil
}

func orDefault[T any](v *T, d T) T {
	if v == nil {
		return d
	}
	return *v
}

func insertSession(ctx context.Context, tx *sql.Tx, projectID, line, sessionID, state string, f Fields) error {
	now := db.Now()
	_, err := tx.ExecContext(ctx, `INSERT INTO lineage_sessions (id, project_id, line, role, kind, session_id, parent_session_id, context_tokens, input_tokens, cached_input_tokens, output_tokens, last_api_at, head_sha, state, summary, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		db.NewULID(), projectID, line, orDefault(f.Role, "worker"), orDefault(f.Kind, "codex"), sessionID, f.ParentSessionID, f.ContextTokens,
		orDefault(f.InputTokens, 0), orDefault(f.CachedInputTokens, 0), orDefault(f.OutputTokens, 0), f.LastAPIAt, f.HeadSHA, state, f.Summary, now, now)
	return err
}

func createInTx(ctx context.Context, tx *sql.Tx, projectID, line, sessionID string, f Fields) (Session, error) {
	existing, err := sessionByID(ctx, tx, projectID, sessionID)
	if err != nil {
		return Session{}, err
	}
	if existing != nil {
		return Session{}, conflict("lineage_session_exists", "session", *existing)
	}
	if err := insertSession(ctx, tx, projectID, line, sessionID, "active", f); err != nil {
		return Session{}, err
	}
	return mustSession(ctx, tx, projectID, sessionID)
}

func advanceInTx(ctx context.Context, tx *sql.Tx, projectID, line, sessionID string, f Fields, now string) (Advanced, error) {
	var out Advanced
	existing, err := sessionByID(ctx, tx, projectID, sessionID)
	if err != nil {
		return out, err
	}
	if existing != nil && existing.Line != line {
		return out, conflict("lineage_line_mismatch", "session_line", existing.Line)
	}
	previous, err := optional(ScanSession(tx.QueryRowContext(ctx, "SELECT "+SessionCols+" FROM lineage_sessions WHERE project_id = ? AND line = ? AND state = 'checkpoint' AND session_id <> ?", projectID, line, sessionID)))
	if err != nil {
		return out, err
	}
	if previous != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE lineage_sessions SET state = 'retired', updated_at = ? WHERE id = ?", now, previous.ID); err != nil {
			return out, err
		}
	}
	if existing != nil {
		_, err = tx.ExecContext(ctx, `UPDATE lineage_sessions SET state = 'checkpoint', role = COALESCE(?, role), kind = COALESCE(?, kind),
			parent_session_id = COALESCE(?, parent_session_id), context_tokens = COALESCE(?, context_tokens),
			input_tokens = COALESCE(?, input_tokens), cached_input_tokens = COALESCE(?, cached_input_tokens), output_tokens = COALESCE(?, output_tokens),
			last_api_at = COALESCE(?, last_api_at), head_sha = COALESCE(?, head_sha), summary = COALESCE(?, summary), updated_at = ? WHERE id = ?`,
			f.Role, f.Kind, f.ParentSessionID, f.ContextTokens, f.InputTokens, f.CachedInputTokens, f.OutputTokens, f.LastAPIAt, f.HeadSHA, f.Summary, now, existing.ID)
	} else {
		if f.ParentSessionID == nil && previous != nil {
			f.ParentSessionID = &previous.SessionID
		}
		err = insertSession(ctx, tx, projectID, line, sessionID, "checkpoint", f)
	}
	if err != nil {
		return out, err
	}
	if out.Session, err = mustSession(ctx, tx, projectID, sessionID); err != nil {
		return out, err
	}
	if previous != nil {
		if out.Retired, err = sessionByID(ctx, tx, projectID, previous.SessionID); err != nil {
			return out, err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE lineage_claims SET state = 'abandoned', updated_at = ?
		WHERE project_id = ? AND line = ? AND state = 'open' AND base_session_id <> ?`, now, projectID, line, sessionID)
	return out, err
}

func claimTarget(c Claim, sessionID *string) (string, error) {
	switch c.Mode {
	case "resume":
		return c.BaseSessionID, nil
	case "fork":
		if c.WorkSessionID != nil {
			return *c.WorkSessionID, nil
		}
		if sessionID != nil {
			return *sessionID, nil
		}
		return "", invalid("work_session_id", "fork claim has no work_session_id")
	}
	return "", errClaimNotFound()
}

func advanceWithClaimInTx(ctx context.Context, tx *sql.Tx, projectID, line, claimID string, sessionID *string, f Fields) (Advanced, error) {
	claim, err := mustClaim(ctx, tx, projectID, claimID)
	if err != nil {
		return Advanced{}, err
	}
	if line == "" {
		line = claim.Line
	} else if claim.Line != line {
		return Advanced{}, conflict("lineage_line_mismatch", "claim_line", claim.Line)
	}
	if claim.State != "open" {
		return Advanced{}, errClaimClosed(claim)
	}
	current, err := checkpointOf(ctx, tx, projectID, line)
	if err != nil {
		return Advanced{}, err
	}
	if current == nil || current.SessionID != claim.BaseSessionID {
		return Advanced{}, conflict("lineage_checkpoint_moved", "checkpoint", current)
	}
	target, err := claimTarget(claim, sessionID)
	if err != nil {
		return Advanced{}, err
	}
	if sessionID != nil && *sessionID != target {
		e := conflict("lineage_claim_session_mismatch", "expected_session_id", target)
		e.Body["session_id"] = *sessionID
		return Advanced{}, e
	}
	now := db.Now()
	out, err := advanceInTx(ctx, tx, projectID, line, target, f, now)
	if err != nil {
		return Advanced{}, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE lineage_claims SET state = 'advanced', updated_at = ? WHERE id = ?", now, claim.ID); err != nil {
		return Advanced{}, err
	}
	updated, err := mustClaim(ctx, tx, projectID, claimID)
	if err != nil {
		return Advanced{}, err
	}
	out.Claim = &updated
	return out, nil
}

func claimInTx(ctx context.Context, tx *sql.Tx, projectID, line, mode string, holder, backup, work *string) (Claimed, error) {
	cp, err := checkpointOf(ctx, tx, projectID, line)
	if err != nil {
		return Claimed{}, err
	}
	if cp == nil {
		return Claimed{}, errCheckpointNotFound()
	}
	if mode == "resume" {
		busy, err := optional(ScanClaim(tx.QueryRowContext(ctx, "SELECT "+ClaimCols+" FROM lineage_claims WHERE project_id = ? AND line = ? AND mode = 'resume' AND state = 'open'", projectID, line)))
		if err != nil {
			return Claimed{}, err
		}
		if busy != nil {
			if busy.BaseSessionID == cp.SessionID {
				return Claimed{}, conflict("lineage_line_busy", "claim", *busy)
			}
			if _, err := tx.ExecContext(ctx, "UPDATE lineage_claims SET state = 'abandoned', updated_at = ? WHERE id = ?", db.Now(), busy.ID); err != nil {
				return Claimed{}, err
			}
		}
	}
	id, now := db.NewULID(), db.Now()
	if _, err := tx.ExecContext(ctx, `INSERT INTO lineage_claims (id, project_id, line, mode, holder_bot_id, base_session_id, base_head_sha, backup_session_id, work_session_id, state, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'open', ?, ?)`, id, projectID, line, mode, holder, cp.SessionID, cp.HeadSHA, backup, work, now, now); err != nil {
		return Claimed{}, err
	}
	claim, err := mustClaim(ctx, tx, projectID, id)
	return Claimed{Claim: claim, Checkpoint: *cp}, err
}

func abandonInTx(ctx context.Context, tx *sql.Tx, projectID, claimID string) (Claim, error) {
	row, err := mustClaim(ctx, tx, projectID, claimID)
	if err != nil || row.State == "abandoned" {
		return row, err
	}
	if row.State != "open" {
		return Claim{}, errClaimClosed(row)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE lineage_claims SET state = 'abandoned', updated_at = ? WHERE id = ?", db.Now(), row.ID); err != nil {
		return Claim{}, err
	}
	return mustClaim(ctx, tx, projectID, claimID)
}

func setWorkSessionInTx(ctx context.Context, tx *sql.Tx, projectID, claimID, work string) (Claim, error) {
	row, err := mustClaim(ctx, tx, projectID, claimID)
	if err != nil {
		return Claim{}, err
	}
	if row.State != "open" {
		return Claim{}, errClaimClosed(row)
	}
	if row.Mode != "fork" {
		return Claim{}, invalid("mode", "only fork claims accept work_session_id")
	}
	if _, err := tx.ExecContext(ctx, "UPDATE lineage_claims SET work_session_id = ?, updated_at = ? WHERE id = ?", work, db.Now(), row.ID); err != nil {
		return Claim{}, err
	}
	return mustClaim(ctx, tx, projectID, claimID)
}

func retireInTx(ctx context.Context, tx *sql.Tx, projectID, sessionID string) (Session, error) {
	row, err := mustSession(ctx, tx, projectID, sessionID)
	if err != nil || row.State == "retired" {
		return row, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE lineage_sessions SET state = 'retired', updated_at = ? WHERE id = ?", db.Now(), row.ID); err != nil {
		return Session{}, err
	}
	return mustSession(ctx, tx, projectID, sessionID)
}

type ancestor struct {
	input, cached, output int64
}

func recordRolloutInTx(ctx context.Context, tx *sql.Tx, projectID, sessionID string, total usage, contextTokens int64) (bool, error) {
	row, err := sessionByID(ctx, tx, projectID, sessionID)
	if err != nil || row == nil {
		return false, err
	}
	own := ancestor{max(total.input, 0), max(total.cached, 0), max(total.output, 0)}
	includeParent := false
	if row.ParentSessionID != nil {
		var sum ancestor
		visited := map[string]bool{sessionID: true}
		recorded, first := false, true
		for next := row.ParentSessionID; next != nil; {
			if len(visited) >= 64 || visited[*next] {
				break
			}
			visited[*next] = true
			parent, err := sessionByID(ctx, tx, projectID, *next)
			if err != nil {
				return false, err
			}
			if parent == nil {
				break
			}
			if first && (parent.InputTokens > 0 || parent.CachedInputTokens > 0 || parent.OutputTokens > 0) {
				recorded = true
			}
			first = false
			sum.input = saturatingAdd(sum.input, parent.InputTokens)
			sum.cached = saturatingAdd(sum.cached, parent.CachedInputTokens)
			sum.output = saturatingAdd(sum.output, parent.OutputTokens)
			next = parent.ParentSessionID
		}
		if recorded {
			own = ancestor{max(own.input-sum.input, 0), max(own.cached-sum.cached, 0), max(own.output-sum.output, 0)}
		} else {
			includeParent = true
		}
	}
	var ctxValue *int64
	if contextTokens >= 0 {
		ctxValue = &contextTokens
	}
	_, err = tx.ExecContext(ctx, `UPDATE lineage_sessions SET input_tokens = ?, cached_input_tokens = ?, output_tokens = ?, tokens_include_parent = ?,
		context_tokens = COALESCE(?, context_tokens), updated_at = ? WHERE id = ?`,
		own.input, own.cached, own.output, includeParent, ctxValue, db.Now(), row.ID)
	return err == nil, err
}

func saturatingAdd(sum, v int64) int64 {
	v = max(v, 0)
	if sum > 1<<63-1-v {
		return 1<<63 - 1
	}
	return sum + v
}
