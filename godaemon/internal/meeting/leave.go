package meeting

import (
	"slices"
	"strings"
	"unicode"
)

var (
	leaveWords = []string{"離開會議", "請離開會議", "請離開", "可以離開了", "leavethemeeting", "pleaseleavethemeeting"}
	namedWords = append([]string{"離開", "請你離開", "你離開", "你可以離開了", "請你離開會議", "你離開會議", "可以離開會議了", "你可以離開會議了", "離開這個會議", "請離開這個會議", "退出會議", "請退出會議", "leave", "pleaseleave"}, leaveWords...)
	callsOut   = []string{"嗨", "欸", "誒", "喂", "嘿", "哎", "好", "那", "hey", "hi", "ok", "okay"}
	softEnds   = []string{"吧", "啊", "喔", "哦", "囉", "啰", "謝謝", "thanks", "thankyou"}

	leaveScript = map[rune]rune{'离': '離', '开': '開', '会': '會', '议': '議', '请': '請', '这': '這', '个': '個', '谢': '謝', '诶': '誒'}
)

func spokenLeave(text string, name nameMatcher) bool {
	said := strings.Map(func(ch rune) rune {
		if unicode.IsSpace(ch) || unicode.IsPunct(ch) || unicode.IsSymbol(ch) {
			return -1
		}
		if r, ok := leaveScript[ch]; ok {
			return r
		}
		return unicode.ToLower(ch)
	}, text)
	if slices.Contains(leaveWords, said) {
		return true
	}
	for _, end := range softEnds {
		if rest, ok := strings.CutSuffix(said, end); ok {
			said = rest
			break
		}
	}
	for _, words := range namedWords {
		called, ok := strings.CutSuffix(said, words)
		if !ok || called == "" {
			continue
		}
		starts := []string{called}
		for _, c := range callsOut {
			if rest, ok := strings.CutPrefix(called, c); ok {
				starts = append(starts, rest)
			}
		}
		if slices.ContainsFunc(starts, func(who string) bool { return who == "claude" || name.is(who) }) {
			return true
		}
	}
	return false
}
