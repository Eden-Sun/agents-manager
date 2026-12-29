package agyscreen

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const signingInText = "Signing in..."

func IsSigningIn(screen string) bool {
	lines := composer.Lines(screen)
	tail := lines[max(len(lines)-dialogTailLines, 0):]
	signing := false
	for _, l := range tail {
		if isComposerRow(l) {
			return false
		}
		row := strings.TrimSpace(stripANSI(l))
		row = strings.TrimLeftFunc(row, func(c rune) bool { return isSpinner(c) || c == ' ' })
		if strings.HasPrefix(row, signingInText) {
			signing = true
		}
	}
	if !signing {
		return false
	}
	_, blocked := BlockingDialog(screen)
	return !blocked
}
