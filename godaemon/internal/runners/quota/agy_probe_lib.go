package quota

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	AgyProbeTimeout = 40 * time.Second
	AgyPaneBegin    = "AM_AGY_BEGIN"
	AgyPaneDone     = "AM_AGY_DONE="
	AgyProbeLabel   = "am-quota-agy"
	AgyLoginWatch   = 20 * time.Second
	AgyTokenFile    = ".gemini/antigravity-cli/antigravity-oauth-token"
	agyDefaultExe   = "agy"
)

func AgyFail(reason, message string) ProbeFail {
	return ProbeFail{Reason: reason, Message: RedactURLs(message)}
}

var agyAuthFail = ProbeFail{Auth: true}

func AgyEnvAssignments(env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		if tools.ValidEnvName(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s ", k, herdr.ShQuote(env[k]))
	}
	return b.String()
}

func agyExe(exe *string) string {
	if exe == nil {
		return herdr.ShQuote(agyDefaultExe)
	}
	return herdr.ShQuote(*exe)
}

func AgyProbeScript(exe *string, env map[string]string) string {
	e, a := agyExe(exe), AgyEnvAssignments(env)
	return `d=$(mktemp -d 2>/dev/null) || exit 1; cd "$d" || exit 1; ` +
		`(AGY_CLI_DISABLE_AUTO_UPDATE=true ` + a + e + ` usage --output-format json </dev/null 2>&1; echo $? > "$d/rc") | tee "$d/out"; ` +
		`rc=$(cat "$d/rc" 2>/dev/null || echo 1); ` +
		`if [ "$rc" -ne 0 ] && grep -qiE 'unknown|unrecognized|no such|invalid.*command|usage of agy' "$d/out" 2>/dev/null; then ` +
		`AGY_CLI_DISABLE_AUTO_UPDATE=true ` + a + e + ` -p /usage --output-format json </dev/null; rc=$?; fi; ` +
		`cd / ; rm -rf "$d"; exit $rc`
}

func AgyPaneProbeCommand(exe *string, env map[string]string) string {
	e, a := agyExe(exe), AgyEnvAssignments(env)
	return `d=$(mktemp -d 2>/dev/null) && cd "$d" && { printf '\nAM_AGY_%s\n' BEGIN; ` +
		`(AGY_CLI_DISABLE_AUTO_UPDATE=true ` + a + e + ` usage --output-format json </dev/null 2>&1; echo $? > "$d/rc") | tee "$d/out"; ` +
		`rc=$(cat "$d/rc" 2>/dev/null || echo 1); ` +
		`if [ "$rc" -ne 0 ] && grep -qiE 'unknown|unrecognized|no such|invalid.*command|usage of agy' "$d/out" 2>/dev/null; then ` +
		`AGY_CLI_DISABLE_AUTO_UPDATE=true ` + a + e + ` -p /usage --output-format json </dev/null 2>&1; rc=$?; fi; ` +
		`cd /; rm -rf "$d"; ` +
		`printf '\nAM_AGY_%s=%s\n' DONE "$rc"; } || printf '\nAM_AGY_%s=%s\n' DONE 1`
}

func AgyPaneModelsCommand(exe *string, env map[string]string) string {
	e, a := agyExe(exe), AgyEnvAssignments(env)
	return `d=$(mktemp -d 2>/dev/null) && cd "$d" && { printf '\nAM_AGY_%s\n' BEGIN; ` +
		`AGY_CLI_DISABLE_AUTO_UPDATE=true ` + a + e + ` models </dev/null 2>&1; rc=$?; cd /; rm -rf "$d"; ` +
		`printf '\nAM_AGY_%s=%s\n' DONE "$rc"; } || printf '\nAM_AGY_%s=%s\n' DONE 1`
}

func agyKickModel(model *string) string {
	if model == nil {
		return ""
	}
	return "--model " + herdr.ShQuote(*model) + " "
}

func AgyKickScript(exe *string, env map[string]string, model *string) string {
	e, a := agyExe(exe), AgyEnvAssignments(env)
	return `d=$(mktemp -d 2>/dev/null) || exit 1; cd "$d" || exit 1; ` +
		`AGY_CLI_DISABLE_AUTO_UPDATE=true ` + a + e + ` --disable-slash-commands --print-timeout 60s --effort low ` + agyKickModel(model) + `-p hi </dev/null 2>&1; rc=$?; ` +
		`cd / ; rm -rf "$d"; exit $rc`
}

func AgyPaneKickCommand(exe *string, env map[string]string, model *string) string {
	e, a := agyExe(exe), AgyEnvAssignments(env)
	return `d=$(mktemp -d 2>/dev/null) && cd "$d" && { printf '\nAM_AGY_%s\n' BEGIN; ` +
		`AGY_CLI_DISABLE_AUTO_UPDATE=true ` + a + e + ` --disable-slash-commands --print-timeout 60s --effort low ` + agyKickModel(model) + `-p hi </dev/null 2>&1; rc=$?; cd /; rm -rf "$d"; ` +
		`printf '\nAM_AGY_%s=%s\n' DONE "$rc"; } || printf '\nAM_AGY_%s=%s\n' DONE 1`
}

func AgyKickOutcome(timedOut, ok bool, text string) error {
	if AgyAuthRequired(text) || AgyModelsSignInRequired(text) {
		return agyAuthFail
	}
	if timedOut {
		return AgyFail("timeout", "agy 7d 開窗請求逾時")
	}
	if !ok {
		return AgyFail("kick", "agy 7d 開窗請求失敗："+AgyTail(text, 3))
	}
	return nil
}

func AgyModelsSignInRequired(text string) bool {
	return strings.Contains(strings.ToLower(text), "please sign in")
}

func AgyAfterBegin(screen string) string {
	if i := strings.LastIndex(screen, AgyPaneBegin); i >= 0 {
		return screen[i+len(AgyPaneBegin):]
	}
	return screen
}

type AgyPaneResult struct {
	RC   int
	Text string
}

func AgyPaneDoneOf(screen string) (AgyPaneResult, bool) {
	done := strings.LastIndex(screen, AgyPaneDone)
	if done < 0 {
		return AgyPaneResult{}, false
	}
	rc := 1
	line, _, _ := strings.Cut(screen[done+len(AgyPaneDone):], "\n")
	if v, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(line, "\r")), 10, 32); err == nil {
		rc = int(v)
	}
	head := screen[:done]
	body := ""
	if i := strings.LastIndex(head, AgyPaneBegin); i >= 0 {
		body = head[i+len(AgyPaneBegin):]
	}
	return AgyPaneResult{RC: rc, Text: strings.TrimSpace(body)}, true
}

func AgyAuthRequired(text string) bool {
	t := strings.ToLower(text)
	return strings.Contains(t, "authentication required") || strings.Contains(t, "please visit the url to log in")
}

func AgyVerifyRequired(text string) bool {
	t := strings.ToLower(text)
	return strings.Contains(t, "eligibility check failed") || strings.Contains(t, "verify your account")
}

func AgyJSONLine(text string) (string, bool) {
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(strings.TrimSuffix(l, "\r"))
		if strings.HasPrefix(l, "{") && strings.HasSuffix(l, "}") {
			return l, true
		}
	}
	return "", false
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

func AgyTail(text string, n int) string {
	t := strings.TrimSpace(RedactURLs(strings.TrimSpace(text)))
	r := []rune(t)
	if len(r) > n {
		r = r[len(r)-n:]
	}
	return string(r)
}

func agyVerifyFailure(host, text string) ProbeFail {
	return AgyFail("verify", fmt.Sprintf("`agy -p /usage` on %s needs its Google account verified in a browser: %s", host, AgyTail(text, 200)))
}

func AgyReadUsage(host string, rc *int, text string) ([]KeyedQuota, error) {
	if line, ok := AgyJSONLine(text); ok {
		if q, ok := qm.ParseAgyUsage(line); ok {
			return []KeyedQuota{{Key: "agy", Quota: q}}, nil
		}
	}
	if q, ok := qm.ParseAgyUsage(text); ok {
		return []KeyedQuota{{Key: "agy", Quota: q}}, nil
	}
	if AgyAuthRequired(text) {
		return nil, agyAuthFail
	}
	if AgyVerifyRequired(text) {
		return nil, agyVerifyFailure(host, text)
	}
	if rc != nil && *rc != 0 {
		return nil, AgyFail("exit", fmt.Sprintf("`agy -p /usage` on %s exited with %d: %s", host, *rc, AgyTail(text, 200)))
	}
	return nil, AgyFail("unreadable", fmt.Sprintf("`agy -p /usage` on %s printed no readable quota window: %s", host, AgyTail(text, 200)))
}

func isOtherFail(err error) bool {
	pf, ok := err.(ProbeFail)
	return ok && !pf.Auth
}

func AgyReadLocalRun(host string, timedOut bool, stdout, stderr string, timeoutSecs int) ([]KeyedQuota, error) {
	if timedOut {
		if found, err := AgyReadUsage(host, nil, stdout); err == nil {
			return found, nil
		}
		if AgyAuthRequired(stdout) || AgyAuthRequired(stderr) {
			return nil, agyAuthFail
		}
		seen := stdout
		if !AgyVerifyRequired(stdout) && (AgyVerifyRequired(stderr) || strings.TrimSpace(stdout) == "") {
			seen = stderr
		}
		return nil, AgyProbeTimeoutFailure(host, timeoutSecs, seen)
	}
	found, err := AgyReadUsage(host, nil, stdout)
	if err != nil && isOtherFail(err) {
		if AgyAuthRequired(stderr) {
			return nil, agyAuthFail
		}
		if AgyVerifyRequired(stderr) {
			return nil, agyVerifyFailure(host, stderr)
		}
	}
	return found, err
}

func AgyProbeTimeoutFailure(host string, timeoutSecs int, seen string) ProbeFail {
	if AgyVerifyRequired(seen) {
		return agyVerifyFailure(host, seen)
	}
	return AgyFail("timeout", fmt.Sprintf("`agy -p /usage` on %s did not finish within %ds; output: %s", host, timeoutSecs, AgyTail(seen, 200)))
}

type AgyProbeError struct {
	Reason  string
	Message string
	At      string
}

type AgyProbeErrors struct {
	mu sync.Mutex
	m  map[string]AgyProbeError
}

func NewAgyProbeErrors() *AgyProbeErrors { return &AgyProbeErrors{m: map[string]AgyProbeError{}} }

func (p *AgyProbeErrors) Set(host string, e *AgyProbeError) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	prev, had := p.m[host]
	switch {
	case e == nil && !had:
		return false
	case e != nil && had && prev.Reason == e.Reason && prev.Message == e.Message:
		return false
	}
	if e == nil {
		delete(p.m, host)
	} else {
		p.m[host] = *e
	}
	return true
}

func (p *AgyProbeErrors) Get(host string) (AgyProbeError, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.m[host]
	return e, ok
}

func (p *AgyProbeErrors) ToolsJSON(host string, toolsJSON map[string]any) map[string]any {
	e, ok := p.Get(host)
	if !ok {
		return toolsJSON
	}
	agy, ok := toolsJSON["agy"].(map[string]any)
	if !ok {
		return toolsJSON
	}
	agy["quota_error"] = map[string]any{"reason": e.Reason, "message": e.Message, "at": e.At}
	return toolsJSON
}
