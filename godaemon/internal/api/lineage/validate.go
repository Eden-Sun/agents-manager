package lineage

import (
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
)

const (
	maxIDLen        = 200
	maxSummaryChars = 500
	lineRule        = "1–64 chars of [A-Za-z0-9._-], starting with a letter or digit"
	idRule          = "1–200 printable ASCII chars without spaces"
)

var rfc3339 = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,9})?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

func invalid(field, message string) *apierr.Error {
	return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "reason": "invalid_lineage_field", "field": field, "message": message}}
}

func validSessionID(id string) bool {
	if id == "" || len(id) > maxIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '!' || id[i] > '~' {
			return false
		}
	}
	return true
}

func validHeadSHA(sha string) bool {
	return len(sha) >= 7 && len(sha) <= 64 && strings.Trim(sha, "0123456789abcdefABCDEF") == ""
}

func cleanSummary(s string) (*string, bool) {
	one := strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(one) > maxSummaryChars {
		return nil, false
	}
	return opt(&one), true
}

func opt(v *string) *string {
	if v == nil {
		return nil
	}
	t := strings.TrimSpace(*v)
	if t == "" {
		return nil
	}
	return &t
}

func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

type sessionBody struct {
	Line              string
	SessionID         *string
	ClaimID           *string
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

type sessionInput struct {
	line      string
	sessionID *string
	claimID   *string
	fields    Fields
}

func parseSession(b sessionBody, allowEmptyLine bool) (in sessionInput, e *apierr.Error, unsure bool) {
	in.line = strings.TrimSpace(b.Line)
	if !(allowEmptyLine && in.line == "") && !ValidLine(in.line) {
		return in, invalid("line", lineRule), false
	}
	in.sessionID = opt(b.SessionID)
	if in.sessionID != nil && !validSessionID(*in.sessionID) {
		return in, invalid("session_id", idRule), false
	}
	in.claimID = opt(b.ClaimID)
	if in.claimID != nil && !validSessionID(*in.claimID) {
		return in, invalid("claim_id", idRule), false
	}
	f := &in.fields
	f.Role = opt(b.Role)
	if f.Role != nil && *f.Role != "worker" && *f.Role != "thinker" {
		return in, invalid("role", "worker or thinker"), false
	}
	f.Kind = opt(b.Kind)
	if f.Kind != nil && *f.Kind != "codex" {
		return in, invalid("kind", "only codex sessions are tracked"), false
	}
	f.ParentSessionID = opt(b.ParentSessionID)
	if f.ParentSessionID != nil && !validSessionID(*f.ParentSessionID) {
		return in, invalid("parent_session_id", idRule), false
	}
	if f.ParentSessionID != nil && in.sessionID != nil && *f.ParentSessionID == *in.sessionID {
		return in, invalid("parent_session_id", "a session is not its own parent"), false
	}
	for _, n := range []struct {
		name string
		v    *int64
	}{{"context_tokens", b.ContextTokens}, {"input_tokens", b.InputTokens}, {"cached_input_tokens", b.CachedInputTokens}, {"output_tokens", b.OutputTokens}} {
		if n.v != nil && *n.v < 0 {
			return in, invalid(n.name, "must not be negative"), false
		}
	}
	f.ContextTokens, f.InputTokens, f.CachedInputTokens, f.OutputTokens = b.ContextTokens, b.InputTokens, b.CachedInputTokens, b.OutputTokens
	f.LastAPIAt = opt(b.LastAPIAt)
	if f.LastAPIAt != nil {
		if _, err := time.Parse(time.RFC3339Nano, *f.LastAPIAt); err != nil || !rfc3339.MatchString(*f.LastAPIAt) {
			return in, nil, true
		}
	}
	if head := opt(b.HeadSHA); head != nil {
		lowered := lowerASCII(*head)
		if !validHeadSHA(lowered) {
			return in, invalid("head_sha", "7–64 hex chars"), false
		}
		f.HeadSHA = &lowered
	}
	if b.Summary != nil {
		s, ok := cleanSummary(*b.Summary)
		if !ok {
			return in, invalid("summary", "one line, at most 500 chars"), false
		}
		f.Summary = s
	}
	return in, nil, false
}
