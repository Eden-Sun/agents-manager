package quota

import "strings"

var grokLoginMarkers = []string{
	"sign in to grok",
	"approve in your browser",
	"waiting for approval",
	"you are not authenticated",
	"not logged in",
	"authentication required",
	"run `grok login`",
}

func ShouldProbeGrok(loggedIn *bool, cooling bool) bool {
	return loggedIn != nil && *loggedIn && !cooling
}

func IsGrokLoginScreen(screen string) bool {
	low := asciiLower(screen)
	for _, m := range grokLoginMarkers {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}
