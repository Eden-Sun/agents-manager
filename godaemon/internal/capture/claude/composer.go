package claude

import (
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
)

func ComposerVisible(screen string) bool {
	_, ok := composerTop(rustLines(screen))
	return ok
}

func ComposerStatusRows(lines []string) (status, footer []string, ok bool) {
	prompt := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "❯") || strings.HasPrefix(lines[i], " ❯") {
			prompt = i
			break
		}
	}
	if prompt < 1 {
		return nil, nil, false
	}
	top := prompt - 1
	if !isFullRule(lines[top]) {
		return nil, nil, false
	}
	bottom := -1
	for i := prompt + 1; i < len(lines); i++ {
		if isFullRule(lines[i]) {
			bottom = i
			break
		}
	}
	if bottom < 0 {
		return nil, nil, false
	}
	for _, line := range lines[prompt+1 : bottom] {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "  ") {
			return nil, nil, false
		}
	}
	footer = lines[bottom+1:]
	for _, line := range footer {
		row := strings.TrimSpace(line)
		if row != "" && !isStatusChrome(row) && !strings.HasPrefix(row, "esc to interrupt") &&
			!strings.HasPrefix(row, "◐") && !isTokenCount(row) {
			return nil, nil, false
		}
	}
	above := lines[max(top-8, 0):top]
	start := statusZoneStartBy(above, len(above), func(line string) bool {
		return isStatusChrome(strings.TrimSpace(line)) || ActiveStatusRow(line)
	})
	return above[start:], footer, true
}

func isTokenCount(row string) bool {
	n, ok := strings.CutSuffix(row, " tokens")
	if !ok || n == "" {
		return false
	}
	for i := 0; i < len(n); i++ {
		if c := n[i]; !(c >= '0' && c <= '9' || c == ',') {
			return false
		}
	}
	return true
}

func ActiveStatusRow(line string) bool {
	row := strings.TrimLeftFunc(line, unicode.IsSpace)
	if len(line)-len(row) > 3 {
		return false
	}
	runningTool := false
	if tool, ok := strings.CutPrefix(row, "⎿"); ok {
		tool = strings.TrimLeftFunc(tool, unicode.IsSpace)
		runningTool = strings.HasPrefix(tool, "Running…") || strings.HasPrefix(tool, "Running...")
	}
	return isZoneBusy(row) || runningTool || compacting.ScreenShows(row)
}
