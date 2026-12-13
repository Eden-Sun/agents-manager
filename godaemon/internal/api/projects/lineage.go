package projects

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/lineage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

var lineageStates = []string{"checkpoint", "active", "retired"}

type lineTokens struct {
	InputTokens       int64   `json:"input_tokens"`
	CachedInputTokens int64   `json:"cached_input_tokens"`
	OutputTokens      int64   `json:"output_tokens"`
	HitRatio          float64 `json:"hit_ratio"`
	SavedInputTokens  int64   `json:"saved_input_tokens"`
	IncludesParent    bool    `json:"includes_parent"`
}

type lineStat struct {
	Line            string           `json:"line"`
	Checkpoint      *lineage.Session `json:"checkpoint"`
	OpenClaimsCount int64            `json:"open_claims_count"`
	RecentClaims    []lineage.Claim  `json:"recent_claims"`
	Tokens          lineTokens       `json:"tokens"`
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

func lineageRead(ep endpoint) endpoint {
	return func(d deps.Deps, w http.ResponseWriter, r *http.Request) *apiError {
		if !axumbody.Path(w, r, "id") {
			return nil
		}
		p, _ := auth.FromContext(r.Context())
		_, bot := p.CallerBot()
		if bot && !deps.P2GroupEnabled(lineage.Group) {
			deps.Proxy(w, r)
			return nil
		}
		return ep(d, w, r)
	}
}

func lineageReader(d deps.Deps, r *http.Request) *apiError {
	id := r.PathValue("id")
	if e := lineage.CheckReader(r, d.DB, id); e != nil {
		return &apiError{status: e.Status, body: e.Body}
	}
	_, e := liveProject(r.Context(), d.DB, id)
	return e
}

func lineageList(d deps.Deps, w http.ResponseWriter, r *http.Request) *apiError {
	id := r.PathValue("id")
	var rawLine, rawState string
	if !axumbody.Query(w, r, axumjson.Default("line", &rawLine), axumjson.Default("state", &rawState)) {
		return nil
	}
	if apiErr := lineageReader(d, r); apiErr != nil {
		return apiErr
	}
	line := optTrim(rawLine)
	if line != nil && !lineage.ValidLine(*line) {
		return invalidLineage("line", "1–64 chars of [A-Za-z0-9._-], starting with a letter or digit")
	}
	state := optTrim(rawState)
	if state != nil && !contains(lineageStates, *state) {
		return invalidLineage("state", "checkpoint, active or retired")
	}
	rows, err := d.DB.QueryContext(r.Context(), `SELECT `+lineage.SessionCols+` FROM lineage_sessions
		WHERE project_id = ? AND (? IS NULL OR line = ?) AND (? IS NULL OR state = ?)
		ORDER BY line, CASE state WHEN 'checkpoint' THEN 0 WHEN 'active' THEN 1 ELSE 2 END, updated_at DESC, id DESC`,
		id, line, line, state, state)
	if err != nil {
		return dbError(err)
	}
	defer rows.Close()
	sessions := []lineage.Session{}
	for rows.Next() {
		s, err := lineage.ScanSession(rows)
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
	if apiErr := lineageReader(d, r); apiErr != nil {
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
		st := lineStat{Line: line, RecentClaims: []lineage.Claim{}}

		cpRow := d.DB.QueryRowContext(ctx, `SELECT `+lineage.SessionCols+` FROM lineage_sessions
			WHERE project_id = ? AND line = ? AND state = 'checkpoint' LIMIT 1`, projectID, line)
		cp, err := lineage.ScanSession(cpRow)
		switch {
		case err == nil:
			st.Checkpoint = &cp
		case err != sql.ErrNoRows:
			return nil, err
		}

		if err := d.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM lineage_claims
			WHERE project_id = ? AND line = ? AND state = 'open'`, projectID, line).Scan(db.StrictDests(&st.OpenClaimsCount)...); err != nil {
			return nil, err
		}

		claimRows, err := d.DB.QueryContext(ctx, `SELECT `+lineage.ClaimCols+` FROM lineage_claims
			WHERE project_id = ? AND line = ? ORDER BY created_at DESC, id DESC LIMIT 5`, projectID, line)
		if err != nil {
			return nil, err
		}
		for claimRows.Next() {
			c, err := lineage.ScanClaim(claimRows)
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
			Scan(db.StrictDests(&input, &cached, &output, &saved, &includes)...); err != nil {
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
		if err := rows.Scan(db.StrictDests(&s)...); err != nil {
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
