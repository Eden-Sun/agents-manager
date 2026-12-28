package transcript

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
)

type Exchange struct {
	Prompt          string
	PromptIndex     *uint64
	Reply           *string
	Closed          bool
	At              *string
	Kind            string
	ScheduledTaskID string
}

func (e Exchange) Key() string {
	if e.PromptIndex != nil {
		return "p" + strconv.FormatUint(*e.PromptIndex, 10)
	}
	return "q" + ShortHash([]byte(strings.TrimSpace(e.Prompt)))
}

func ShortHash(content []byte) string {
	return fmt.Sprintf("%016x", lcaux.Fingerprint(string(content)))[:12]
}

func PromptMatches(seen, prompt string) bool {
	seen = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(seen), "…."))
	return seen != "" && agentrelay.SamePrompt(seen, prompt)
}

func lines(text string) []string {
	out := strings.Split(text, "\n")
	for i, l := range out {
		out[i] = strings.TrimSuffix(l, "\r")
	}
	return out
}

func IsStartupScreen(text string) bool {
	var rows []string
	for _, l := range lines(text) {
		rows = append(rows, strings.TrimSpace(strings.Trim(strings.TrimSpace(l), "│")))
	}
	return hasMenuPair(rows, "New worktree", "ctrl+w") &&
		hasMenuPair(rows, "Resume session", "ctrl+r") &&
		hasMenuPair(rows, "Quit", "ctrl+q")
}

func hasMenuPair(rows []string, label, key string) bool {
	for _, row := range rows {
		for off := 0; off <= len(row); {
			i := strings.Index(row[off:], label)
			if i < 0 {
				break
			}
			at := off + i + len(label)
			if strings.TrimLeftFunc(row[at:], unicode.IsSpace) == key {
				return true
			}
			off = at
		}
	}
	return false
}

func IsSlashCommand(text string) bool {
	t := strings.TrimSpace(text)
	if strings.Contains(t, "\n") || !strings.HasPrefix(t, "/") {
		return false
	}
	fields := strings.Fields(t[1:])
	if len(fields) == 0 {
		return false
	}
	for _, c := range fields[0] {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == ':') {
			return false
		}
	}
	return true
}
