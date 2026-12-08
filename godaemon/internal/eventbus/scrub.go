package eventbus

import (
	"slices"
	"strings"
)

var tokenMetricKeys = []string{
	"input_tokens",
	"output_tokens",
	"total_tokens",
	"prompt_tokens",
	"completion_tokens",
	"reasoning_tokens",
	"cached_tokens",
	"thinking_tokens",
	"cache_read_input_tokens",
	"cache_creation_input_tokens",
}

var tokenMetricSuffixes = []string{
	"_input_tokens",
	"_output_tokens",
	"_prompt_tokens",
	"_completion_tokens",
	"_reasoning_tokens",
	"_cached_tokens",
	"_thinking_tokens",
}

var nameKeyedParents = []string{"hosts", "identities", "shell_identities", "kinds"}

func isCredentialKey(key string) bool {
	key = asciiLower(key)
	usageCounter := !strings.Contains(key, "secret") &&
		(slices.Contains(tokenMetricKeys, key) ||
			key == "recache_tokens_if_cold" || key == "context_used_tokens" ||
			slices.ContainsFunc(tokenMetricSuffixes, func(s string) bool { return strings.HasSuffix(key, s) }) ||
			slices.ContainsFunc(tokenMetricKeys, func(m string) bool { return strings.HasPrefix(key, m+"_") }))
	return !usageCounter && (strings.Contains(key, "token") || strings.Contains(key, "secret"))
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func scrub(v any, nameKeyed bool) {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if !nameKeyed && isCredentialKey(k) {
				delete(t, k)
				continue
			}
			scrub(child, slices.Contains(nameKeyedParents, k))
		}
	case []any:
		for _, item := range t {
			scrub(item, false)
		}
	}
}
