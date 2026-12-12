package loginline

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

func trimDots(s string) string {
	return strings.TrimSpace(strings.TrimRight(strings.TrimSpace(s), ".。"))
}

func IsNotLoggedIn(text string) bool {
	t := strings.TrimLeft(strings.TrimSpace(text), "⎿ \t")
	t = lowerASCII(strings.TrimSpace(strings.TrimRight(t, ".。")))
	rest, ok := strings.CutPrefix(t, "not logged in")
	if !ok {
		return false
	}
	rest = strings.TrimLeftFunc(strings.TrimLeft(strings.TrimLeftFunc(rest, unicode.IsSpace), "·"), unicode.IsSpace)
	return strings.TrimPrefix(rest, "please ") == "run /login"
}

func IsCodexAuthFailure(text string) bool {
	t := lowerASCII(trimDots(text))
	if rest, ok := strings.CutPrefix(t, "error: "); ok {
		t = rest
	} else {
		t = strings.TrimPrefix(t, "error:")
	}
	t = strings.TrimSpace(t)
	if t == "" || strings.Contains(t, "\n") || utf8.RuneCountInString(t) > 300 {
		return false
	}
	words := []string{"already been used", "already used", "expired", "revoked", "invalid", "sign in again", "log in again"}
	refreshFailed := (strings.HasPrefix(t, "your access token could not be refreshed") || strings.HasPrefix(t, "refresh token")) &&
		slices.ContainsFunc(words, func(w string) bool { return strings.Contains(t, w) })
	return refreshFailed || strings.HasPrefix(t, "unexpected status 401") || strings.HasPrefix(t, "401 unauthorized")
}

func HasLoginPrompt(kind string) bool {
	return kind == "claude" || kind == "codex" || kind == muse.Kind
}

func IsAuthFailure(kind, text string) bool {
	switch kind {
	case "claude":
		return IsNotLoggedIn(text)
	case "codex":
		return IsCodexAuthFailure(text)
	case muse.Kind:
		return muse.IsAuthFailureLine(text)
	}
	return false
}
