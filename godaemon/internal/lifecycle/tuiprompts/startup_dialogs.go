package tuiprompts

import "strings"

type StartupDialog int

const (
	NoStartupDialog StartupDialog = iota
	RemoteControlQuestion
	ManagedSettingsQuestion
	AccountSwitchQuestion
)

const startupDialogTailLines = 24

func (d StartupDialog) Label() string {
	switch d {
	case RemoteControlQuestion:
		return "Remote Control"
	case ManagedSettingsQuestion:
		return "managed settings"
	case AccountSwitchQuestion:
		return "another account"
	case NoStartupDialog:
	}
	return ""
}

func ClaudeStartupDialog(screen string) (StartupDialog, bool) {
	view := DialogView(screen)
	if name, ok := permissionPromptInner(view); ok {
		switch name {
		case "Bash", "Write", "Edit", "Read", "Fetch", "MCP", "Tool use", "Held message", "Plan":
			return NoStartupDialog, false
		}
	}
	tail := tailOf(nonBlankLines(view), startupDialogTailLines)
	if len(tail) == 0 || ComposerIsIdle(tail) {
		return NoStartupDialog, false
	}
	start := 0
	for i := len(tail) - 1; i >= 0; i-- {
		if isAgentOutputLine(tail[i]) {
			start = i + 1
			break
		}
	}
	body := tail[start:]
	cursor := -1
	for i, l := range body {
		if t, ok := cursorText(l); ok && t != "" {
			cursor = i
		}
	}
	if cursor < 0 || len(body)-1-cursor > menuBelowLines {
		return NoStartupDialog, false
	}
	text := strings.ReplaceAll(flatten(strings.Join(body, "\n")), "’", "'")
	has := func(cues ...string) bool {
		for _, c := range cues {
			if strings.Contains(text, c) {
				return true
			}
		}
		return false
	}
	switch {
	case has("belongs to another account") ||
		(has("different account", "different organization", "another account", "another organization") && has("continue in a copy", "change login")):
		return AccountSwitchQuestion, true
	case has("managed settings") && has("exit claude code"):
		return ManagedSettingsQuestion, true
	case has("remote control"):
		return RemoteControlQuestion, true
	}
	return NoStartupDialog, false
}

func IsClaudeStartupDialog(screen string) bool {
	_, ok := ClaudeStartupDialog(screen)
	return ok
}
