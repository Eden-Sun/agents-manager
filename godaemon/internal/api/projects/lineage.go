package projects

import (
	"context"
	"database/sql"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"net/http"
	"strings"
)

const maxLineLen = 64

var lineageStates = []string{"checkpoint", "active", "retired"}

type lineageSession struct {
	ID                  string  `json:"id"`
	ProjectID           string  `json:"project_id"`
	Line                string  `json:"line"`
	Role                string  `json:"role"`
	Kind                string  `json:"kind"`
	SessionID           string  `json:"session_id"`
	ParentSessionID     *string `json:"parent_session_id"`
	ContextTokens       *int64  `json:"context_tokens"`
	InputTokens         int64   `json:"input_tokens"`
	CachedInputTokens   int64   `json:"cached_input_tokens"`
	OutputTokens        int64   `json:"output_tokens"`
	TokensIncludeParent bool    `json:"tokens_include_parent"`
	LastAPIAt           *string `json:"last_api_at"`
	HeadSHA             *string `json:"head_sha"`
	State               string  `json:"state"`
	Summary             *string `json:"summary"`
	CreatedAt           string  `json:"created_at"`
	UpdatedAt           string  `json:"updated_at"`
}

type lineageClaim struct {
	ID              string  `json:"id"`
	ProjectID       string  `json:"project_id"`
	Line            string  `json:"line"`
	Mode            string  `json:"mode"`
	HolderBotID     *string `json:"holder_bot_id"`
	BaseSessionID   string  `json:"base_session_id"`
	BaseHeadSHA     *string `json:"base_head_sha"`
	BackupSessionID *string `json:"backup_session_id"`
	WorkSessionID   *string `json:"work_session_id"`
	State           string  `json:"state"`
	CreatedAt       string  `json:"created_at"`
	UpdatedAt       string  `json:"updated_at"`
}

type lineTokens struct {
	InputTokens       int64   `json:"input_tokens"`
	CachedInputTokens int64   `json:"cached_input_tokens"`
	OutputTokens      int64   `json:"output_tokens"`
	HitRatio          float64 `json:"hit_ratio"`
	SavedInputTokens  int64   `json:"saved_input_tokens"`
	IncludesParent    bool    `json:"includes_parent"`
}

type lineStat struct {
	Line            string          `json:"line"`
	Checkpoint      *lineageSession `json:"checkpoint"`
	OpenClaimsCount int64           `json:"open_claims_count"`
	RecentClaims    []lineageClaim  `json:"recent_claims"`
	Tokens          lineTokens      `json:"tokens"`
}

const sessionCols = `id, project_id, line, role, kind, session_id, parent_session_id, context_tokens,
	input_tokens, cached_input_tokens, output_tokens, tokens_include_parent, last_api_at, head_sha,
	state, summary, created_at, updated_at`

const claimCols = `id, project_id, line, mode, holder_bot_id, base_session_id, base_head_sha,
	backup_session_id, work_session_id, state, created_at, updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSession(s rowScanner) (lineageSession, error) {
	var v lineageSession
	var parent, lastAPI, head, summary sql.NullString
	var ctxTokens sql.NullInt64
	var includeParent int64
	err := s.Scan(&v.ID, &v.ProjectID, &v.Line, &v.Role, &v.Kind, &v.SessionID, &parent, &ctxTokens,
		&v.InputTokens, &v.CachedInputTokens, &v.OutputTokens, &includeParent, &lastAPI, &head,
		&v.State, &summary, &v.CreatedAt, &v.UpdatedAt)
	if err != nil {
		return lineageSession{}, err
	}
	v.ParentSessionID = dbview.NullStr(parent)
	v.ContextTokens = dbview.NullInt(ctxTokens)
	v.TokensIncludeParent = includeParent != 0
	v.LastAPIAt = dbview.NullStr(lastAPI)
	v.HeadSHA = dbview.NullStr(head)
	v.Summary = dbview.NullStr(summary)
	return v, nil
}

func scanClaim(s rowScanner) (lineageClaim, error) {
	var v lineageClaim
	var holder, baseHead, backup, work sql.NullString
	err := s.Scan(&v.ID, &v.ProjectID, &v.Line, &v.Mode, &holder, &v.BaseSessionID, &baseHead,
		&backup, &work, &v.State, &v.CreatedAt, &v.UpdatedAt)
	if err != nil {
		return lineageClaim{}, err
	}
	v.HolderBotID = dbview.NullStr(holder)
	v.BaseHeadSHA = dbview.NullStr(baseHead)
	v.BackupSessionID = dbview.NullStr(backup)
	v.WorkSessionID = dbview.NullStr(work)
	return v, nil
}

func validLine(line string) bool {
	if line == "" || len(line) > maxLineLen {
		return false
	}
	first := line[0]
	if !isASCIIAlnum(first) {
		return false
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		if !isASCIIAlnum(c) && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func isASCIIAlnum(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func optTrim(v string) *string {
	t := strings.TrimSpace(v)
	if t == "" {
		return nil
	}
	return &t
}

func invalidLineage(field, message string) *apiError {
	return &apiError{status: http.StatusBadRequest, body: map[string]any{"error": "bad_request", "reason": "invalid_lineage_field", "field": field, "message": message}}
}

func lineageList(d deps.Deps, w http.ResponseWriter, r *http.Request) *apiError {
	id := r.PathValue("id")
	if _, apiErr := liveProject(r.Context(), d.DB, id); apiErr != nil {
		return apiErr
	}
	q := r.URL.Query()
	line := optTrim(q.Get("line"))
	if line != nil && !validLine(*line) {
		return invalidLineage("line", "1–64 chars of [A-Za-z0-9._-], starting with a letter or digit")
	}
	state := optTrim(q.Get("state"))
	if state != nil && !contains(lineageStates, *state) {
		return invalidLineage("state", "checkpoint, active or retired")
	}
	rows, err := d.DB.QueryContext(r.Context(), `SELECT `+sessionCols+` FROM lineage_sessions
		WHERE project_id = ? AND (? IS NULL OR line = ?) AND (? IS NULL OR state = ?)
		ORDER BY line, CASE state WHEN 'checkpoint' THEN 0 WHEN 'active' THEN 1 ELSE 2 END, updated_at DESC, id DESC`,
		id, line, line, state, state)
	if err != nil {
		return dbError(err)
	}
	defer rows.Close()
	sessions := []lineageSession{}
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return dbError(err)
		}
		sessions = append(sessions, s)
	}
	if err := rows.Err(); err != nil {
		return dbError(err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"project_id": id, "sessions": sessions})
	return nil
}

func lineageStats(d deps.Deps, w http.ResponseWriter, r *http.Request) *apiError {
	id := r.PathValue("id")
	if _, apiErr := liveProject(r.Context(), d.DB, id); apiErr != nil {
		return apiErr
	}
	lines, err := lineStats(r, d, id)
	if err != nil {
		return dbError(err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"project_id": id, "lines": lines})
	return nil
}

func lineStats(r *http.Request, d deps.Deps, projectID string) ([]lineStat, error) {
	ctx := r.Context()
	names, err := queryStrings(ctx, d, `SELECT DISTINCT line FROM (
		SELECT line FROM lineage_sessions WHERE project_id = ?
		UNION
		SELECT line FROM lineage_claims WHERE project_id = ?
	) ORDER BY line`, projectID, projectID)
	if err != nil {
		return nil, err
	}
	out := []lineStat{}
	for _, line := range names {
		st := lineStat{Line: line, RecentClaims: []lineageClaim{}}

		cpRow := d.DB.QueryRowContext(ctx, `SELECT `+sessionCols+` FROM lineage_sessions
			WHERE project_id = ? AND line = ? AND state = 'checkpoint' LIMIT 1`, projectID, line)
		cp, err := scanSession(cpRow)
		switch {
		case err == nil:
			st.Checkpoint = &cp
		case err != sql.ErrNoRows:
			return nil, err
		}

		if err := d.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM lineage_claims
			WHERE project_id = ? AND line = ? AND state = 'open'`, projectID, line).Scan(&st.OpenClaimsCount); err != nil {
			return nil, err
		}

		claimRows, err := d.DB.QueryContext(ctx, `SELECT `+claimCols+` FROM lineage_claims
			WHERE project_id = ? AND line = ? ORDER BY created_at DESC, id DESC LIMIT 5`, projectID, line)
		if err != nil {
			return nil, err
		}
		for claimRows.Next() {
			c, err := scanClaim(claimRows)
			if err != nil {
				claimRows.Close()
				return nil, err
			}
			st.RecentClaims = append(st.RecentClaims, c)
		}
		if err := claimRows.Err(); err != nil {
			claimRows.Close()
			return nil, err
		}
		claimRows.Close()

		var input, cached, output, saved, includes int64
		if err := d.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(input_tokens), 0), COALESCE(SUM(cached_input_tokens), 0),
			COALESCE(SUM(output_tokens), 0),
			COALESCE(SUM(CASE WHEN tokens_include_parent = 0 THEN cached_input_tokens ELSE 0 END), 0),
			COALESCE(MAX(tokens_include_parent), 0)
			FROM lineage_sessions WHERE project_id = ? AND line = ?`, projectID, line).
			Scan(&input, &cached, &output, &saved, &includes); err != nil {
			return nil, err
		}
		st.Tokens = lineTokens{InputTokens: input, CachedInputTokens: cached, OutputTokens: output, SavedInputTokens: saved, IncludesParent: includes != 0}
		if input > 0 {
			st.Tokens.HitRatio = float64(cached) / float64(input)
		}
		out = append(out, st)
	}
	return out, nil
}

func queryStrings(ctx context.Context, d deps.Deps, query string, args ...any) ([]string, error) {
	rows, err := d.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
