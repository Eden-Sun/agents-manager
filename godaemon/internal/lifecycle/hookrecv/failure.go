package hookrecv

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
)

type FailureReason int

const (
	FailureRateLimit FailureReason = iota + 1
	FailureAuth
	FailureAPI
	FailureInterrupted
	FailurePermanent
	FailureUnknown
)

func (r FailureReason) Label() string {
	switch r {
	case FailureRateLimit:
		return "額度或速率限制"
	case FailureAuth:
		return "帳號或授權"
	case FailureAPI:
		return "API 錯誤"
	case FailureInterrupted:
		return "使用者中斷"
	case FailurePermanent:
		return "不會自動重試的錯誤"
	case FailureUnknown:
		return "未分類"
	}
	return "未分類"
}

func (r FailureReason) String() string {
	switch r {
	case FailureRateLimit:
		return "RateLimit"
	case FailureAuth:
		return "Auth"
	case FailureAPI:
		return "Api"
	case FailureInterrupted:
		return "Interrupted"
	case FailurePermanent:
		return "Permanent"
	case FailureUnknown:
		return "Unknown"
	}
	return "Unknown"
}

const errorTextMax = 300

var errorWords = []string{
	"error", "limit", "fail", "denied", "unauthori", "forbidden", "overload", "billing", "credit", "on hold", "invalid",
	"not found", "not allowed", "expired", "exceed", "login", "log in", "auth", "quota", "timeout", "timed out", "connection",
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func reasonOfErrorEnum(e string) (FailureReason, bool) {
	switch e {
	case "rate_limit":
		return FailureRateLimit, true
	case "authentication_failed", "oauth_org_not_allowed", "cloud_credential_error":
		return FailureAuth, true
	case "account_on_hold", "billing_error", "invalid_request", "model_not_found":
		return FailurePermanent, true
	}
	return 0, false
}

func errorSentence(p any) *string {
	m := trimmed(str(p, "last_assistant_message"))
	if m == nil || strings.Contains(*m, "\n") || utf8.RuneCountInString(*m) > errorTextMax {
		return nil
	}
	if !containsAny(asciiLower(*m), errorWords...) {
		return nil
	}
	return m
}

func maskURLs(s string) string {
	var out strings.Builder
	for {
		at := -1
		for _, p := range []string{"https://", "http://"} {
			if i := strings.Index(s, p); i >= 0 && (at < 0 || i < at) {
				at = i
			}
		}
		if at < 0 {
			break
		}
		out.WriteString(s[:at])
		tail := s[at:]
		end := strings.IndexFunc(tail, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(`"'<>)]`, r) })
		if end < 0 {
			end = len(tail)
		}
		if q := strings.IndexAny(tail[:end], "?#"); q >= 0 {
			out.WriteString(tail[:q])
			out.WriteString("?…")
		} else {
			out.WriteString(tail[:end])
		}
		s = tail[end:]
	}
	out.WriteString(s)
	return out.String()
}

func tidyFailureText(t string) string {
	flat := maskURLs(strings.Join(strings.Fields(t), " "))
	if utf8.RuneCountInString(flat) > errorTextMax {
		return string([]rune(flat)[:errorTextMax]) + "…"
	}
	return flat
}

func failureText(p any, legacy *string) *string {
	t := or(or(errorSentence(p), trimmed(str(p, "error_details"))), legacy)
	if t == nil {
		return nil
	}
	tidy := tidyFailureText(*t)
	return &tidy
}

func quotaLineOf(candidates ...*string) *string {
	for _, c := range candidates {
		if c != nil && (classify.IsQuotaLimit(*c) || classify.IsQuotaExhaustion(*c)) {
			return c
		}
	}
	return nil
}

func FailureDetail(p any) *string {
	for _, k := range []string{"reason", "failure_reason", "stop_reason", "error_type", "errorType", "subtype", "error", "message", "detail"} {
		x, _ := get(p, k)
		switch v := x.(type) {
		case string:
			if s := nonEmpty(strings.TrimSpace(v)); s != nil {
				return s
			}
		case map[string]any:
			for _, inner := range []string{"message", "type", "code"} {
				if s := trimmed(str(v, inner)); s != nil {
					return s
				}
			}
		}
	}
	return nil
}

func ClassifyFailure(detail *string) FailureReason {
	t := ""
	if detail != nil {
		t = asciiLower(*detail)
	}
	words := strings.FieldsFunc(t, func(r rune) bool {
		return !(r == '_' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	})
	for _, w := range words {
		if w == "esc" {
			return FailureInterrupted
		}
	}
	switch {
	case containsAny(t, "interrupt", "cancel", "abort", "user_stop", "user stop"):
		return FailureInterrupted
	case classify.IsQuotaExhaustion(t) || containsAny(t, "rate limit", "rate_limit", "ratelimit", "quota", "429", "overloaded"):
		return FailureRateLimit
	case containsAny(t, "402"):
		return FailureAPI
	case containsAny(t, "auth", "401", "403", "credential", "unauthorized", "forbidden", "login", "api key", "api_key"):
		return FailureAuth
	case strings.TrimSpace(t) == "":
		return FailureUnknown
	}
	return FailureAPI
}
