package ghauth

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

var tokenPrefixes = [...]string{"github_pat_", "ghp_", "gho_", "ghu_", "ghs_", "ghr_"}

func RedactSecrets(s string) string {
	return redactCounting(s, func(int) {})
}

func redactCounting(s string, onCopy func(int)) string {
	var out strings.Builder
	out.Grow(len(s))
	copied := 0
	i := 0
	for i < len(s) {
		if p := tokenPrefixAt(s[i:]); p != "" {
			if i > copied {
				onCopy(i - copied)
				out.WriteString(s[copied:i])
			}
			out.WriteString(p)
			out.WriteString("***")
			i += len(p)
			for i < len(s) && isTokenByte(s[i]) {
				i++
			}
			copied = i
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	if len(s) > copied {
		onCopy(len(s) - copied)
		out.WriteString(s[copied:])
	}
	return out.String()
}

func tokenPrefixAt(s string) string {
	for _, p := range tokenPrefixes {
		if strings.HasPrefix(s, p) {
			return p
		}
	}
	return ""
}

func isTokenByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func up(err error) *ports.LcError { return upstream(err.Error()) }

func upstream(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: RedactSecrets(message)}
}

func bad(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBad, Message: message}
}

func lcMessage(e *ports.LcError) string {
	switch e.Kind {
	case ports.LcUpstream, ports.LcBad:
		return RedactSecrets(e.Message)
	case ports.LcNotFound:
		return "not found: " + e.Message
	case ports.LcConflict, ports.LcBadValue, ports.LcNotFoundValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
		raw, err := serdejson.MarshalString(e.Body)
		if err != nil {
			return string(e.Kind)
		}
		return RedactSecrets(raw)
	}
	return RedactSecrets(e.Error())
}

type secret struct{ value string }

func (secret) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, "<redacted>") }
func (secret) LogValue() slog.Value         { return slog.StringValue("<redacted>") }
func (secret) MarshalJSON() ([]byte, error) { return []byte(`"<redacted>"`), nil }

func (*session) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "ghauth.session{redacted}") }
func (*session) LogValue() slog.Value       { return slog.StringValue("ghauth.session{redacted}") }

func (deviceStart) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "ghauth.deviceStart{redacted}")
}
func (deviceStart) LogValue() slog.Value { return slog.StringValue("ghauth.deviceStart{redacted}") }

func (tokenPoll) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "ghauth.tokenPoll{redacted}") }
func (tokenPoll) LogValue() slog.Value       { return slog.StringValue("ghauth.tokenPoll{redacted}") }

func (Service) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "ghauth.Service{redacted}") }
func (Service) LogValue() slog.Value       { return slog.StringValue("ghauth.Service{redacted}") }
