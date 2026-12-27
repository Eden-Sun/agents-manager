package meeting

import "strings"

func leavePhrase(text string, name nameMatcher) bool {
	addressed := func(part string) bool {
		return part == "claude" || part == name.text || name.sounded(part, true)
	}
	for _, command := range []string{"離開會議", "請離開會議", "請離開", "可以離開了", "你可以離開了", "你先離開吧", "離開這場會議", "請離開這場會議", "leavethemeeting", "pleaseleavethemeeting"} {
		if text == command {
			return true
		}
		if before, ok := strings.CutSuffix(text, command); ok && addressed(before) {
			return true
		}
		if after, ok := strings.CutPrefix(text, command); ok && addressed(after) {
			return true
		}
	}
	return false
}
