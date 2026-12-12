package classify

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

func SaturateBucket(q *ports.QuotaSnapshot, banner, at string) (string, bool) {
	return saturateBucket(q, asciiLower(banner), at)
}

func FallbackUntil(banner, at string) (string, bool) {
	return fallbackUntil(asciiLower(banner), at)
}
