package composer

import "strings"

func CodexFooterModel(words []string) (string, []string) {
	if len(words) == 0 {
		return "", nil
	}
	name, rest := words[0], words[1:]
	if !CodexDisplayName(name) {
		return name, rest
	}
	for len(rest) > 0 && rest[0][0] >= 'A' && rest[0][0] <= 'Z' {
		name += "-" + rest[0]
		rest = rest[1:]
	}
	return name, rest
}

func CodexDisplayName(first string) bool { return strings.HasPrefix(first, "GPT-") }
