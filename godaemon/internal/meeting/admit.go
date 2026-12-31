package meeting

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

func words(list string) []string { return strings.Split(list, "|") }

var (
	openers    = words("那麼|那么|那個|那个|然後|然后|所以|請問|请问|對了|对了|好的|另外|還有|还有|再來|再来|不過|不过|但是|可是|就是|那|好|嗯|呃|啊|喔|哦|欸|诶")
	politeness = words("麻煩你|麻烦你|麻煩|麻烦|請你|请你|請|请|可不可以|可以|能不能|能否|可否|能|你|妳|您")
	requests   = words("幫|帮|告訴|告诉|給我|给我|說明|说明|解釋|解释|再說一|再说一|再說明|再说明|再說清楚|再说清楚|再講|再讲|再解釋|再解释|再來一次|再来一次|再詳|再详|再舉|再举|再補充|再补充|再整理|再總結|再总结|" +
		"講一|讲一|說一下|说一下|說說|说说|講講|讲讲|多說|多说|舉例|举例|列出|整理|總結|总结|繼續|继续|接著說|接着说|詳細|详细|補充|补充|翻譯|翻译|重複|重复|換句話|换句话|簡單說|简单说|比較一下|比较一下|唸|念一")
	asking  = words("請問|请问|嗎|吗|什麼|什么|甚麼|怎麼|怎么|怎樣|怎样|如何|是否|為何|为何|何時|何时|多少|幾點|几点|幾號|几号|幾月|几月|幾天|几天|幾次|几次|幾個|几个|第幾|第几|哪|誰|谁")
	unasked = strings.NewReplacer(blanked(words("沒什麼|没什么|沒有什麼|没有什么|什麼都|什么都|不怎麼|不怎么|沒怎麼|没怎么|多多少少|多少有|沒多少|没多少|哪怕|哪知|誰都|谁都|誰也|谁也|這幾天|这几天|那幾天|那几天|這幾個|这几个|那幾個|那几个|有幾個|有几个|這幾次|这几次|" +
		"不知道為什麼|不知道为什么|知道怎麼|知道怎么|知道什麼|知道什么")...)...)

	englishOpeners = words("ok|okay|so|and|then|well|also|but|now|actually|um|uh|yes|yeah|great|thanks|thank you|sorry|hey|hi|no|right|cool|sure|hmm|oh|anyway|however|first|second|finally|tomorrow|today|yesterday|wait|please")
	englishStarts  = words("what about|how about|tell|explain|give|show|summarize|summarise|repeat|say|list|describe|compare|continue|elaborate|translate|walk me|help|check|read|go on|let's hear|" +
		"can we|can i|could we|would it|could it|can it|is it|is that|is this|is there|are you|are we|are there|are they|am i|do you|do we|do they|does it|does that|does this|did you|did we|did it|should we|should i|shall we|may i|might it|have you|have we|has it|was it|was that|were you")
	englishAsides = words("can you|could you|would you|will you|please|just")
	englishWhole  = words("again|again please|more|more please|more details|more details please|one more time|one more time please")
	plainAsks     = words("說|说|講|讲|解釋|解释|整理|幫|帮|給|给|列|比較|比较|重複|重复|翻譯|翻译|總結|总结|補充|补充|回答|告訴|告诉")
	notAName      = []rune("我他她你您的了是有在要會会這这那哪什怎誰谁幾几多為为嗎吗呢請请幫帮再說说講讲能可不沒没很都也就還还又跟和與与對对把被讓让給给想問问覺觉看如果因所以然後后但雖虽已經经個个些點点次第上下中前後天年月週周時时麻謝谢辛苦恭喜告訴诉解釋释繼继續续詳详細细舉举例列出整理總总結结簡简單单補补充翻譯译重複复比較较接著着目現现最首先其之")
)

const shortQuestion = 8

var (
	clauseEnds      = regexp.MustCompile(`[,，。.、；;!！?？]+`)
	englishQuestion = regexp.MustCompile(`^(what|why|how|when|where|who|which|whose)(('s| (about|is|are|was|were|do|does|did|should|would|could|can|will|has|have|had|not|much|many|long|come|if|else|one|time))\b|[^a-z']*$)`)
	reporting       = regexp.MustCompile(`^((那麼|那么|那|所以|然後|然后|好|嗯)[，, ]*)*((我們|我们|他們|他们|我|他|她|公司|這|这|就)[^嗎吗]{0,4}(知道|了解|清楚|懂|確定|确定|說|说|是|看|覺得|觉得|決定|决定|取決|取决|反對|反对|想)|看|決定|决定|取決|取决|就是)`)
)

func cutAny(text string, list []string) (string, bool) {
	for _, w := range list {
		if rest, ok := strings.CutPrefix(text, w); ok {
			return rest, true
		}
	}
	return text, false
}

func trimmed(text string) string {
	return strings.TrimFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) })
}

func afterOpeners(text string) string {
	text = trimmed(strings.ToLower(text))
	for {
		rest, ok := cutAny(text, openers)
		if !ok {
			for _, w := range englishOpeners {
				if r, found := strings.CutPrefix(text, w); found && r != "" && !unicode.IsLetter([]rune(r)[0]) {
					rest, ok = r, true
					break
				}
			}
		}
		if !ok || trimmed(rest) == "" {
			return text
		}
		text = trimmed(rest)
	}
}

func clauses(text string) (out []string) {
	for _, c := range clauseEnds.Split(strings.ToLower(text), -1) {
		if c = trimmed(c); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func asksInWords(clause string) bool {
	said := unasked.Replace(clause)
	if strings.HasSuffix(said, "嗎") || strings.HasSuffix(said, "吗") {
		return true
	}
	after := afterOpeners(said)
	if strings.HasPrefix(trimmed(clause), "請問") || strings.HasPrefix(trimmed(clause), "请问") {
		return true
	}
	if !has(said, asking) && !eitherOr(said) {
		return false
	}
	return !reporting.MatchString(clause) && (hasStart(after, asking) || len([]rune(after)) <= shortQuestion)
}

func eitherOr(text string) bool {
	runes := []rune(text)
	for i := 1; i+1 < len(runes); i++ {
		if runes[i] == '不' && runes[i-1] == runes[i+1] && runes[i-1] != '不' && unicode.Is(unicode.Han, runes[i-1]) {
			return true
		}
	}
	return has(text, words("有沒有|有没有|可不可"))
}

func asks(text string) bool {
	whole := trimmed(strings.ToLower(text))
	if strings.ContainsAny(text, "?？") && (len([]rune(whole)) > 3 && unicode.Is(unicode.Han, []rune(whole)[0]) || len(strings.Fields(whole)) > 1) {
		return true
	}
	rest := afterOpeners(text)
	for {
		r, ok := cutAny(rest, englishAsides)
		if !ok || r != "" && unicode.IsLetter([]rune(r)[0]) {
			break
		}
		rest = afterOpeners(r)
	}
	if slices.Contains(englishWhole, whole) || slices.Contains(englishWhole, rest) {
		return true
	}
	for _, w := range englishStarts {
		if r, ok := strings.CutPrefix(rest, w); ok && (r == "" || !unicode.IsLetter([]rune(r)[0])) {
			return true
		}
	}
	if englishQuestion.MatchString(rest) || elliptical(whole) {
		return true
	}
	return slices.ContainsFunc(clauses(rest), requested) || slices.ContainsFunc(clauses(text), asksInWords)
}

func requested(clause string) bool {
	clause = afterOpeners(clause)
	for polite := false; ; {
		if hasStart(clause, requests) || polite && hasStart(clause, plainAsks) {
			return true
		}
		polite = polite || strings.HasPrefix(clause, "請") || strings.HasPrefix(clause, "请")
		rest, ok := cutAny(clause, politeness)
		if !ok && polite {
			rest, ok = strings.CutPrefix(clause, "再")
		}
		if !ok {
			return false
		}
		clause = rest
	}
}

func namesSomeoneAsAddress(text string) bool {
	rest := afterOpeners(text)
	end := strings.IndexFunc(rest, func(r rune) bool {
		return r == ',' || r == '，' || r == '、' || r == '你' || r == '妳' || r == '您'
	})
	if end <= 0 {
		return false
	}
	head := trimmed(rest[:end])
	runes := []rune(head)
	if len(runes) == 0 {
		return false
	}
	if !unicode.Is(unicode.Han, runes[0]) {
		return len(strings.Fields(head)) == 1 && len(runes) <= 12 && !slices.Contains(englishOpeners, head) && !slices.Contains(englishStarts, head)
	}
	if len(runes) > 4 {
		return false
	}
	if calledForm(runes) {
		return true
	}
	after := rest[end:]
	if !strings.HasPrefix(after, "你") && !has(after, directed) && !strings.HasPrefix(after, "您") && !strings.HasPrefix(after, "妳") {
		return false
	}
	return !slices.ContainsFunc(runes, func(r rune) bool { return slices.Contains(notAName, r) })
}

func callNames(name string) []string {
	name, _, _ = strings.Cut(strings.ToLower(name), "(")
	name, _, _ = strings.Cut(name, "（")
	name = strings.TrimSpace(name)
	out := []string{name}
	if runes := []rune(name); len(runes) > 0 && unicode.Is(unicode.Han, runes[0]) {
		if len(runes) == 3 {
			out = append(out, string(runes[1:]))
		}
	} else if fields := strings.Fields(name); len(fields) > 1 {
		out = append(out, fields[0])
	}
	return slices.DeleteFunc(out, func(n string) bool { return len([]rune(n)) < 2 })
}

func addressesKnown(text, who string, known []string) bool {
	rest := afterOpeners(text)
	for _, other := range known {
		if other == who {
			continue
		}
		for _, n := range callNames(other) {
			han := unicode.Is(unicode.Han, []rune(n)[0])
			bounded := func(r string) bool { return han || r == "" || !unicode.IsLetter([]rune(r)[0]) }
			if after, ok := strings.CutPrefix(rest, n); ok && bounded(after) {
				return true
			}
			for _, mark := range []string{"，", ",", "、", "問", "问", "你"} {
				if strings.HasSuffix(rest, mark+n) || strings.HasSuffix(rest, mark+" "+n) {
					return true
				}
			}
			if strings.Contains(rest, n+"你") || strings.Contains(rest, n+" 你") {
				return true
			}
		}
	}
	return false
}

func addressedElsewhere(text, who string, known []string) bool {
	return forOthers(text) || namesSomeoneAsAddress(text) || addressesKnown(text, who, known)
}

func differs(a, b string) bool { return a != "" && b != "" && a != b }

func (v *voice) follow(text, who string, known []string, called, mention bool, now time.Time) {
	if called {
		v.caller, v.talked = who, false
		v.followCap, v.admitted = time.Time{}, time.Time{}
		return
	}
	if v.presentation != "" {
		return
	}
	admitted := false
	defer func() {
		v.talked = !admitted
		v.stale = v.stale || v.talked && v.state == holding
	}()
	if now.Before(v.admitted) {
		if differs(who, v.asker) || addressedElsewhere(text, who, known) {
			v.admitted, v.followUntil, v.followCap = time.Time{}, v.spent, v.spentCap
		}
		return
	}
	if !v.followOpen(now) || mention || isBareAck(text) || !asks(text) || differs(who, v.caller) || addressedElsewhere(text, who, known) {
		return
	}
	before := v.followCap
	if v.followCap.IsZero() {
		v.followCap = now.Add(followUpCap)
	}
	if now.Before(v.followCap) {
		v.asker = who
		if who == "" {
			v.asker = v.caller
		}
		v.spent, v.spentCap = v.followUntil, before
		admitted = true
		v.admitted, v.followUntil = now.Add(followUpWindow), time.Time{}
	}
}
