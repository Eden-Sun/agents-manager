package classify

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

func FallbackUntil(lower, at string) (string, bool) { return fallbackUntil(lower, at) }

func SaturateBucket(q *ports.QuotaSnapshot, lower, at string) (string, bool) {
	return saturateBucket(q, lower, at)
}

func ASCIILower(s string) string { return asciiLower(s) }
