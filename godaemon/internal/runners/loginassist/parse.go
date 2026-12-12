package loginassist

import (
	"strings"
	"time"
	"unicode"
)

const (
	Prompt             = "Paste code here if prompted >"
	OutcomeWait        = 8 * time.Second
	OutcomePoll        = 500 * time.Millisecond
	MaxAge             = 20 * time.Minute
	MaxCodeLen         = 1024
	maxURLLen          = 4096
	ReadLines          = 80
	CodexDeviceURL     = "https://auth.openai.com/codex/device"
	AgyCodePrompt      = "If you aren't automatically redirected, paste the authorization code below:"
	AgyMenuTitle       = "Select login method:"
	AgyMenuGoogle      = "1. Google OAuth"
	agyFailure         = "Got an error:"
	agyBackHint        = "Press any key to go back."
	AgyMaxMenuPicks    = 3
	urlPunctuation     = "-._~:/?#[]@!$&'()*+,;=%"
	codePunctuation    = "_.~#:/+=%-"
	loginFailed        = "Login failed"
	failureMaxChars    = 200
	museDevicePrefix   = "https://auth.meta.com/oauth/device/"
	museURLPunctuation = "-._~:/?&=%"
	museMaxURLLen      = 512
)

type Screen struct {
	URL          *string
	AwaitingCode bool
	Failure      *string
	DeviceCode   *string
}

func asciiAlnum(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func isURLChar(c rune) bool {
	return asciiAlnum(c) || strings.ContainsRune(urlPunctuation, c)
}

func all(s string, ok func(rune) bool) bool {
	for _, c := range s {
		if !ok(c) {
			return false
		}
	}
	return true
}

func hasSpace(s string) bool { return strings.IndexFunc(s, unicode.IsSpace) >= 0 }

func takeChars(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

func lines(text string, clean func(string) string) []string {
	if text == "" {
		return nil
	}
	out := strings.Split(text, "\n")
	if out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	for i, l := range out {
		out[i] = clean(strings.TrimRight(l, "\r"))
	}
	return out
}

func asIs(s string) string { return s }

func urlHost(rest string) string {
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		return rest[:i]
	}
	return rest
}

func httpsRest(url string) (string, bool) {
	rest, ok := strings.CutPrefix(url, "https://")
	if !ok || len(url) > maxURLLen || !all(url, isURLChar) {
		return "", false
	}
	return rest, true
}

func IsLoginURL(url string) bool {
	rest, ok := httpsRest(url)
	if !ok {
		return false
	}
	host := urlHost(rest)
	if strings.ContainsAny(host, "@:") {
		return false
	}
	okHost := false
	for _, d := range []string{"claude.com", "claude.ai", "anthropic.com"} {
		if host == d || strings.HasSuffix(host, "."+d) {
			okHost = true
		}
	}
	return okHost && strings.Contains(rest[len(host):], "/oauth/authorize")
}

func IsAgyLoginURL(url string) bool {
	rest, ok := httpsRest(url)
	if !ok {
		return false
	}
	host := urlHost(rest)
	return host == "accounts.google.com" && strings.HasPrefix(rest[len(host):], "/o/oauth2/")
}

func ValidDeviceCode(code string) bool {
	return len(code) >= 4 && len(code) <= 24 && all(code, func(c rune) bool { return asciiAlnum(c) || c == '-' })
}

func ValidCode(code string) bool {
	return code != "" && len(code) <= MaxCodeLen && all(code, func(c rune) bool { return asciiAlnum(c) || strings.ContainsRune(codePunctuation, c) })
}

func failureLine(ls []string) *string {
	for i := len(ls) - 1; i >= 0; i-- {
		if at := strings.Index(ls[i], loginFailed); at >= 0 {
			s := takeChars(strings.TrimSpace(ls[i][at:]), failureMaxChars)
			return &s
		}
	}
	return nil
}

func continuation(url string, rest []string, clean func(string) string) string {
	for _, next := range rest {
		t := clean(next)
		if t == "" || hasSpace(t) || !all(t, isURLChar) {
			break
		}
		url += t
	}
	return url
}

func trimEnd(s string) string { return strings.TrimRightFunc(s, unicode.IsSpace) }

func ParseScreen(text string) Screen {
	ls := lines(text, asIs)
	var out Screen
	for i := len(ls) - 1; i >= 0; i-- {
		at := strings.Index(ls[i], "https://")
		if at < 0 {
			continue
		}
		tail := ls[i][at:]
		url := ""
		if f := strings.Fields(tail); len(f) > 0 {
			url = f[0]
		}
		if len(trimEnd(tail)) == len(url) {
			url = continuation(url, ls[i+1:], trimEnd)
		}
		if IsLoginURL(url) {
			out.URL = &url
			break
		}
	}
	for i := len(ls) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(ls[i]); l != "" {
			out.AwaitingCode = l == Prompt
			break
		}
	}
	out.Failure = failureLine(ls)
	return out
}

func asciiLower(s string) string {
	return strings.Map(func(c rune) rune {
		if c >= 'A' && c <= 'Z' {
			return c + ('a' - 'A')
		}
		return c
	}, s)
}

func ParseDeviceScreen(text string) Screen {
	ls := lines(text, strings.TrimSpace)
	var out Screen
	at := -1
	for i, l := range ls {
		if out.URL == nil && strings.Contains(l, CodexDeviceURL) {
			url := CodexDeviceURL
			out.URL = &url
		}
		if at < 0 && strings.Contains(asciiLower(l), "one-time code") {
			at = i
		}
	}
	if at >= 0 {
		for _, c := range ls[at+1:] {
			if c == "" {
				continue
			}
			if ValidDeviceCode(c) {
				code := c
				out.DeviceCode = &code
			}
			break
		}
	}
	out.Failure = failureLine(ls)
	return out
}

func IsDeviceFlow(kind string) bool { return kind == "codex" || kind == "muse" }

func museDeviceCode(url string) (string, bool) {
	parts := strings.FieldsFunc(url, func(c rune) bool { return c == '?' || c == '&' })
	for _, kv := range parts[1:] {
		if code, ok := strings.CutPrefix(kv, "code="); ok {
			return code, true
		}
	}
	return "", false
}

func ParseMuseScreen(text string) Screen {
	ls := lines(text, asIs)
	var out Screen
	for i := len(ls) - 1; i >= 0; i-- {
		at := strings.Index(ls[i], museDevicePrefix)
		if at < 0 {
			continue
		}
		url := strings.Fields(ls[i][at:])[0]
		code, ok := museDeviceCode(url)
		if !ok {
			continue
		}
		if len(url) <= museMaxURLLen && ValidDeviceCode(code) && all(url, func(c rune) bool { return asciiAlnum(c) || strings.ContainsRune(museURLPunctuation, c) }) {
			out.URL, out.DeviceCode = &url, &code
			break
		}
	}
	return out
}

func AgyMenuCursor(text string) (onGoogle, isMenu bool) {
	ls := lines(text, strings.TrimSpace)
	at := -1
	for i, l := range ls {
		if l == AgyMenuTitle {
			at = i
			break
		}
	}
	if at < 0 {
		return false, false
	}
	for _, l := range ls[at+1:] {
		if rest, ok := strings.CutPrefix(l, ">"); ok && strings.TrimSpace(rest) == AgyMenuGoogle {
			onGoogle = true
		}
		if strings.TrimSpace(strings.TrimLeft(l, ">")) == AgyMenuGoogle {
			isMenu = true
		}
	}
	return onGoogle && isMenu, isMenu
}

func ParseAgyScreen(text string) Screen {
	ls := lines(text, strings.TrimSpace)
	var out Screen
	for i := len(ls) - 1; i >= 0; i-- {
		if !strings.HasPrefix(ls[i], "https://") {
			continue
		}
		if url := continuation(ls[i], ls[i+1:], asIs); IsAgyLoginURL(url) {
			out.URL = &url
			break
		}
	}
	promptAt := -1
	for i := len(ls) - 1; i >= 0; i-- {
		if out.Failure == nil && strings.HasPrefix(ls[i], agyFailure) {
			s := takeChars(ls[i], failureMaxChars)
			out.Failure = &s
		}
		if promptAt < 0 && ls[i] == AgyCodePrompt {
			promptAt = i
		}
	}
	if promptAt >= 0 {
		out.AwaitingCode = true
		for _, l := range ls[promptAt+1:] {
			if strings.HasPrefix(l, agyFailure) || l == agyBackHint {
				out.AwaitingCode = false
			}
		}
	}
	return out
}
