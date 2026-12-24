package quotaagy

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type ProbeFail struct {
	AuthRequired bool
	Reason       string
	Message      string
}

func (f *ProbeFail) Error() string {
	if f.AuthRequired {
		return "AuthRequired"
	}
	return f.Reason + ": " + f.Message
}

func AuthRequiredFail() *ProbeFail { return &ProbeFail{AuthRequired: true} }

func Other(reason, message string) *ProbeFail {
	return &ProbeFail{Reason: reason, Message: RedactURLs(message)}
}

func RedactURLs(text string) string {
	var out strings.Builder
	rest := text
	for {
		i := -1
		for _, p := range []string{"https://", "http://"} {
			if j := strings.Index(rest, p); j >= 0 && (i < 0 || j < i) {
				i = j
			}
		}
		if i < 0 {
			break
		}
		out.WriteString(rest[:i])
		out.WriteString("<URL>")
		end := len(rest)
		if e := strings.IndexFunc(rest[i:], unicode.IsSpace); e >= 0 {
			end = i + e
		}
		rest = rest[end:]
	}
	out.WriteString(rest)
	return out.String()
}

func Tail(text string, n int) string {
	t := strings.TrimSpace(RedactURLs(strings.TrimSpace(text)))
	skip := utf8.RuneCountInString(t) - n
	if skip <= 0 {
		return t
	}
	for i := range t {
		if skip == 0 {
			return t[i:]
		}
		skip--
	}
	return ""
}

func ModelsSignInRequired(text string) bool {
	return strings.Contains(asciiLower(text), "please sign in")
}

func AuthRequired(text string) bool {
	t := asciiLower(text)
	return strings.Contains(t, "authentication required") || strings.Contains(t, "please visit the url to log in")
}

func VerifyRequired(text string) bool {
	t := asciiLower(text)
	return strings.Contains(t, "eligibility check failed") || strings.Contains(t, "verify your account")
}

func verifyFailure(host, text string) *ProbeFail {
	return Other("verify", fmt.Sprintf("`agy -p /usage` on %s needs its Google account verified in a browser: %s", host, Tail(text, 200)))
}

func KickOutcome(timedOut, ok bool, text string) *ProbeFail {
	if AuthRequired(text) || ModelsSignInRequired(text) {
		return AuthRequiredFail()
	}
	if timedOut {
		return Other("timeout", "agy 7d 開窗請求逾時")
	}
	if !ok {
		return Other("kick", "agy 7d 開窗請求失敗："+Tail(text, 200))
	}
	return nil
}

func AfterBegin(screen string) string {
	if i := strings.LastIndex(screen, PaneBegin); i >= 0 {
		return screen[i+len(PaneBegin):]
	}
	return screen
}

func PaneDoneOut(screen string) (int, string, bool) {
	done := strings.LastIndex(screen, PaneDone)
	if done < 0 {
		return 0, "", false
	}
	rc := 1
	if lines := rustLines(screen[done+len(PaneDone):]); len(lines) > 0 {
		if v, err := strconv.ParseInt(strings.TrimSpace(lines[0]), 10, 32); err == nil && rustIntSyntax(strings.TrimSpace(lines[0])) {
			rc = int(v)
		}
	}
	head := screen[:done]
	body := ""
	if i := strings.LastIndex(head, PaneBegin); i >= 0 {
		body = head[i+len(PaneBegin):]
	}
	return rc, strings.TrimSpace(body), true
}

func rustIntSyntax(s string) bool {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "+"), "-")
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func JSONLine(text string) (string, bool) {
	for _, l := range rustLines(text) {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "{") && strings.HasSuffix(l, "}") {
			return l, true
		}
	}
	return "", false
}

func ReadUsage(host string, rc *int, text string) ([]Row, *ProbeFail) {
	if l, ok := JSONLine(text); ok {
		if rows := ParseUsage(l); len(rows) > 0 {
			return rows, nil
		}
	}
	if rows := ParseUsage(text); len(rows) > 0 {
		return rows, nil
	}
	if AuthRequired(text) {
		return nil, AuthRequiredFail()
	}
	if VerifyRequired(text) {
		return nil, verifyFailure(host, text)
	}
	if rc != nil && *rc != 0 {
		return nil, Other("exit", fmt.Sprintf("`agy -p /usage` on %s exited with %d: %s", host, *rc, Tail(text, 200)))
	}
	return nil, Other("unreadable", fmt.Sprintf("`agy -p /usage` on %s printed no readable quota window: %s", host, Tail(text, 200)))
}

func ReadLocalRun(host string, timedOut bool, stdout, stderr string, timeoutSecs uint64) ([]Row, *ProbeFail) {
	if timedOut {
		if rows, fail := ReadUsage(host, nil, stdout); fail == nil {
			return rows, nil
		}
		if AuthRequired(stdout) || AuthRequired(stderr) {
			return nil, AuthRequiredFail()
		}
		seen := stdout
		if !VerifyRequired(stdout) && (VerifyRequired(stderr) || strings.TrimSpace(stdout) == "") {
			seen = stderr
		}
		return nil, ProbeTimeoutFailure(host, timeoutSecs, seen)
	}
	rows, fail := ReadUsage(host, nil, stdout)
	if fail != nil && !fail.AuthRequired {
		if AuthRequired(stderr) {
			return nil, AuthRequiredFail()
		}
		if VerifyRequired(stderr) {
			return nil, verifyFailure(host, stderr)
		}
	}
	return rows, fail
}

func ProbeTimeoutFailure(host string, timeoutSecs uint64, seen string) *ProbeFail {
	if VerifyRequired(seen) {
		return verifyFailure(host, seen)
	}
	return Other("timeout", fmt.Sprintf("`agy -p /usage` on %s did not finish within %ds; output: %s", host, timeoutSecs, Tail(seen, 200)))
}

type ProbeError struct {
	Reason  string
	Message string
	At      string
}

type ProbeErrors struct {
	mu sync.Mutex
	m  map[string]ProbeError
}

func NewProbeErrors() *ProbeErrors { return &ProbeErrors{m: map[string]ProbeError{}} }

func (p *ProbeErrors) Set(host string, err *ProbeError) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, has := p.m[host]
	switch {
	case err == nil && !has:
		return false
	case err != nil && has && err.Reason == cur.Reason && err.Message == cur.Message:
		return false
	}
	if err == nil {
		delete(p.m, host)
	} else {
		p.m[host] = *err
	}
	return true
}

func (p *ProbeErrors) Get(host string) (ProbeError, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.m[host]
	return e, ok
}

func (p *ProbeErrors) ToolsJSON(host string, info map[string]tools.ToolInfo) map[string]any {
	out := make(map[string]any, len(info))
	for k, v := range info {
		out[k] = v
	}
	e, ok := p.Get(host)
	agy, has := info["agy"]
	if !ok || !has {
		return out
	}
	out["agy"] = map[string]any{
		"installed": agy.Installed, "path": agy.Path, "version": agy.Version, "logged_in": agy.LoggedIn,
		"quota_error": map[string]any{"reason": e.Reason, "message": e.Message, "at": e.At},
	}
	return out
}
