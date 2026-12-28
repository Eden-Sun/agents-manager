package voice

import (
	"crypto/sha256"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Fingerprint [32]byte

func ComputeFingerprint(botID string, audio []byte) Fingerprint {
	h := sha256.New()
	h.Write([]byte(botID))
	h.Write([]byte{0})
	h.Write(audio)
	var f Fingerprint
	copy(f[:], h.Sum(nil))
	return f
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func ParseID(b []byte) (string, error) {
	if len(b) != 36 || b[14] != '4' {
		return "", ErrInvalidRequestID
	}
	switch b[19] | 0x20 {
	case '8', '9', 'a', 'b':
	default:
		return "", ErrInvalidRequestID
	}
	for i, c := range b {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return "", ErrInvalidRequestID
			}
		} else if !isHex(c) {
			return "", ErrInvalidRequestID
		}
	}
	return strings.ToLower(string(b)), nil
}

var secretMarkers = []string{"sk-", "api_key", "token=", "bearer ", "password", "secret"}

const maxHostKeywords = 8

func Keywords(bot, project string, hosts ...string) []string {
	var words []string
	hosts = slices.DeleteFunc(slices.Clone(hosts), func(h string) bool { return h == "local" })
	hosts = hosts[:min(len(hosts), maxHostKeywords)]
	for _, name := range append([]string{bot, project, "herdr", "AG Man", "SQLite"}, hosts...) {
		word := strings.TrimFunc(name, unicode.IsSpace)
		lower := asciiLower(word)
		if word == "" || utf8.RuneCountInString(word) > 48 || strings.IndexFunc(name, unicode.IsControl) >= 0 || strings.ContainsAny(word, "<>/\\") || containsAny(lower, secretMarkers) || containsFold(words, word) {
			continue
		}
		words = append(words, word)
	}
	return words
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func containsAny(s string, subs []string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

func containsFold(words []string, w string) bool {
	lw := asciiLower(w)
	for _, x := range words {
		if len(x) == len(w) && asciiLower(x) == lw {
			return true
		}
	}
	return false
}
