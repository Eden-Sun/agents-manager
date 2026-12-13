package lineage

import (
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
)

const maxLineLen = 64

type Session struct {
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

type Claim struct {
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

const SessionCols = `id, project_id, line, role, kind, session_id, parent_session_id, context_tokens,
	input_tokens, cached_input_tokens, output_tokens, tokens_include_parent, last_api_at, head_sha,
	state, summary, created_at, updated_at`

const ClaimCols = `id, project_id, line, mode, holder_bot_id, base_session_id, base_head_sha,
	backup_session_id, work_session_id, state, created_at, updated_at`

type RowScanner interface {
	Scan(dest ...any) error
}

func ScanSession(s RowScanner) (Session, error) {
	var v Session
	var parent, lastAPI, head, summary sql.NullString
	var ctxTokens sql.NullInt64
	var includeParent int64
	err := s.Scan(db.StrictDests(&v.ID, &v.ProjectID, &v.Line, &v.Role, &v.Kind, &v.SessionID, &parent, &ctxTokens,
		&v.InputTokens, &v.CachedInputTokens, &v.OutputTokens, &includeParent, &lastAPI, &head,
		&v.State, &summary, &v.CreatedAt, &v.UpdatedAt)...)
	if err != nil {
		return Session{}, err
	}
	v.ParentSessionID = dbview.NullStr(parent)
	v.ContextTokens = dbview.NullInt(ctxTokens)
	v.TokensIncludeParent = includeParent != 0
	v.LastAPIAt = dbview.NullStr(lastAPI)
	v.HeadSHA = dbview.NullStr(head)
	v.Summary = dbview.NullStr(summary)
	return v, nil
}

func ScanClaim(s RowScanner) (Claim, error) {
	var v Claim
	var holder, baseHead, backup, work sql.NullString
	err := s.Scan(db.StrictDests(&v.ID, &v.ProjectID, &v.Line, &v.Mode, &holder, &v.BaseSessionID, &baseHead,
		&backup, &work, &v.State, &v.CreatedAt, &v.UpdatedAt)...)
	if err != nil {
		return Claim{}, err
	}
	v.HolderBotID = dbview.NullStr(holder)
	v.BaseHeadSHA = dbview.NullStr(baseHead)
	v.BackupSessionID = dbview.NullStr(backup)
	v.WorkSessionID = dbview.NullStr(work)
	return v, nil
}

func ValidLine(line string) bool {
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
