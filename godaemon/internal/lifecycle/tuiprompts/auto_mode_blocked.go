package tuiprompts

import (
	"strings"
	"unicode/utf8"
)

func autoModeHintAt(joined, hint string) bool {
	for start := 0; ; {
		at := strings.Index(joined[start:], hint)
		if at < 0 {
			return false
		}
		at += start
		before := at == 0 || !isASCIIAlnum(rune(joined[at-1]))
		end := at + len(hint)
		after := end == len(joined) || !isASCIIAlnum(rune(joined[end]))
		if before && after {
			return true
		}
		start = at + len(hint)
	}
}

func AutoModeBlockedChoices(line string) (once, always bool) {
	joined := normLine(line)
	once = autoModeHintAt(joined, "ctrl+x o") || autoModeHintAt(joined, "ctrl+xo")
	always = autoModeHintAt(joined, "ctrl+x y") || autoModeHintAt(joined, "ctrl+xy")
	return once, always
}

const autoModeBlockedTailLines = 20

type AutoModeBlockedPrompt struct {
	Question string
	Once     bool
	Always   bool
}

func autoModeBlockedContext(norm string) bool {
	if !strings.Contains(norm, "auto mode") {
		return false
	}
	for _, cue := range []string{"could not check", "couldn't check", "did not run", "blocked", "denied by auto mode", "auto_mode_unchecked"} {
		if strings.Contains(norm, cue) {
			return true
		}
	}
	return false
}

func autoModeBlockedScan(screenText string) (AutoModeBlockedPrompt, bool) {
	tail := tailOf(nonBlankLines(DialogView(screenText)), autoModeBlockedTailLines)
	firstHint, lastHint := -1, -1
	var prompt AutoModeBlockedPrompt
	for i, l := range tail {
		once, always := AutoModeBlockedChoices(l)
		if !once && !always {
			continue
		}
		if firstHint < 0 {
			firstHint = i
		}
		lastHint = i
		prompt.Once = prompt.Once || once
		prompt.Always = prompt.Always || always
	}
	if firstHint < 0 {
		return AutoModeBlockedPrompt{}, false
	}
	contextAt := -1
	for i := 0; i <= firstHint; i++ {
		if autoModeBlockedContext(normLine(tail[i])) {
			contextAt = i
			break
		}
	}
	if contextAt < 0 {
		return AutoModeBlockedPrompt{}, false
	}
	for _, l := range tail[lastHint+1:] {
		if isAgentOutputLine(l) {
			return AutoModeBlockedPrompt{}, false
		}
	}
	var question []string
	for i := contextAt; i < firstHint; i++ {
		question = append(question, flatten(tail[i]))
	}
	if len(question) == 0 {
		question = append(question, flatten(tail[contextAt]))
	}
	prompt.Question = strings.Join(question, " ")
	if utf8.RuneCountInString(prompt.Question) > 500 {
		prompt.Question = string([]rune(prompt.Question)[:500])
	}
	return prompt, true
}

func IsAutoModeBlockedPrompt(screenText string) bool {
	_, ok := autoModeBlockedScan(screenText)
	return ok
}

func ParseAutoModeBlockedPrompt(screenText string) (AutoModeBlockedPrompt, bool) {
	prompt, ok := autoModeBlockedScan(screenText)
	if !ok || !prompt.Once || !prompt.Always || prompt.Question == "" {
		return AutoModeBlockedPrompt{}, false
	}
	tail := tailOf(nonBlankLines(DialogView(screenText)), autoModeBlockedTailLines)
	hintAllow := false
	for _, l := range tail {
		if once, always := AutoModeBlockedChoices(l); (once || always) && strings.Contains(normLine(l), "allow") {
			hintAllow = true
		}
	}
	if !hintAllow || DialogView(screenText) != screenText {
		return AutoModeBlockedPrompt{}, false
	}
	return prompt, true
}

func parseAutoModeBlockedAnswer(screenText string) (AnswerableMenu, *AnswerRefusal) {
	prompt, ok := ParseAutoModeBlockedPrompt(screenText)
	if !ok {
		return AnswerableMenu{}, nil
	}
	return AnswerableMenu{
		Kind:     "claude",
		Question: prompt.Question,
		Options: []AnswerOption{
			{Label: "Allow once (ctrl+x o)", KeySeq: []string{"ctrl+x", "o"}},
			{Label: "Always allow (ctrl+x y)", KeySeq: []string{"ctrl+x", "y"}},
		},
	}, nil
}
