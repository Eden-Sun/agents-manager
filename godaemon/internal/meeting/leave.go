package meeting

import (
	"slices"
	"strings"
	"unicode"
)

var (
	bareLeave = []string{"離開會議", "請離開會議", "請離開", "可以離開了", "你可以離開了", "你先離開吧", "離開這場會議", "請離開這場會議", "leavethemeeting", "pleaseleavethemeeting"}
	namedOnly = []string{"離開", "請你離開", "你離開", "你先離開", "請你離開會議", "你離開會議", "可以離開會議了", "你可以離開會議了", "離開這個會議", "請離開這個會議", "退出", "你可以退出了", "可以退出了", "請退出", "你先退出", "請你退出", "退出會議", "請退出會議", "leave", "pleaseleave"}
	callsOut  = []string{"嗨", "欸", "誒", "喂", "嘿", "哎", "好", "那", "hey", "hi", "ok", "okay"}
	softEnds  = []string{"吧", "啊", "喔", "哦", "囉", "啰", "謝謝", "thanks", "thankyou"}

	leaveScript = map[rune]rune{'离': '離', '开': '開', '会': '會', '议': '議', '请': '請', '这': '這', '场': '場', '个': '個', '谢': '謝', '诶': '誒'}
)

func leaveText(text string) string {
	return strings.Map(func(ch rune) rune {
		if unicode.IsSpace(ch) || unicode.IsPunct(ch) || unicode.IsSymbol(ch) {
			return -1
		}
		if r, ok := leaveScript[ch]; ok {
			return r
		}
		return unicode.ToLower(ch)
	}, text)
}

func spokenLeave(text string, name nameMatcher) bool {
	if strings.ContainsAny(text, `「」『』“”‘’"`) || strings.Count(text, "'") >= 2 {
		return false
	}
	written := leaveText(name.text)
	addressed := func(who string) bool {
		return who != "" && (who == "claude" || who == written || name.sounded(who, true))
	}
	said := leaveText(text)
	short := said
	for _, end := range softEnds {
		if rest, ok := strings.CutSuffix(said, end); ok {
			short = rest
			break
		}
	}
	for _, words := range bareLeave {
		if said == words {
			return true
		}
		if who, ok := strings.CutPrefix(said, words); ok && addressed(who) {
			return true
		}
	}
	for _, said := range []string{said, short} {
		for _, words := range slices.Concat(bareLeave, namedOnly) {
			who, ok := strings.CutSuffix(said, words)
			if !ok {
				continue
			}
			if addressed(who) {
				return true
			}
			for _, call := range callsOut {
				if rest, ok := strings.CutPrefix(who, call); ok && addressed(rest) {
					return true
				}
			}
		}
	}
	return false
}
