package meeting

import (
	"log/slog"
	"slices"
	"strings"
	"unicode"
)

const (
	defaultName   = "弱雞"
	defaultNameB  = "若姬"
	defaultSounds = "ruo/luo/nuo/rou ji/jin"
)

type matchKind int

const (
	matchNone matchKind = iota
	matchCall
	matchQuiet
	matchMention
)

type nameHit struct {
	start, end int
	strong     bool
	s0, s1     string
	raw        []rune
}

var readings = readingTable(map[string]string{
	"ruo": "若弱偌箬爇",
	"luo": "洛落羅罗蘿萝邏逻鑼锣籮箩騾骡螺裸駱骆絡络烙珞摞漯囉啰犖荦",
	"rou": "肉",
	"nuo": "諾诺挪糯懦儺傩搦喏",
	"ji": "雞鸡機机基積积擊击跡迹激姬飢饥肌譏讥磯矶畸稽緝缉羈羁箕嘰叽圾屐乩犄笄齎赍" +
		"及吉即急級级集極极疾籍輯辑棘寂嫉藉脊瘠亟戢楫殛汲岌笈佶幾几己擠挤戟麂" +
		"記记計计技季際际繼继紀纪寄既濟济劑剂忌績绩祭妓伎悸冀薊蓟暨驥骥覬觊髻鯽鲫霽霁稷",
	"jin": "金今斤津筋巾禁襟矜衿緊紧錦锦僅仅謹谨儘盡尽進进近晉晋浸勁劲燼烬靳覲觐縉缙噤瑾槿饉馑",
})

var notTheName = strings.NewReplacer(blanked(
	"若即若離", "若即若离", "若及時", "若及时", "若基於", "若基于", "若記得", "若记得", "若繼續", "若继续",
	"弱機率", "弱机率", "弱幾率", "弱几率", "弱積分", "弱积分", "減弱機", "减弱机", "薄弱機", "薄弱机", "諾基亞", "诺基亚",
	"邏輯", "逻辑", "巡邏記", "巡逻记", "落進", "落进", "若記憶", "若记忆", "若既有", "若記有", "若记有",
	"若今天", "承諾幾", "承诺几",
	"雞肉", "鸡肉", "豬肉", "猪肉", "牛肉", "羊肉", "魚肉", "鱼肉", "肌肉", "骨肉", "皮肉", "血肉",
	"洛基律", "洛基率", "若基律", "若基率", "若機率", "若机率",
	"羅技", "罗技", "裸機", "裸机",
)...)

func blanked(words ...string) []string {
	var out []string
	for _, w := range words {
		out = append(out, w, "|")
	}
	return out
}

func readingTable(from map[string]string) map[rune]string {
	out := map[rune]string{}
	for sound, runes := range from {
		for _, r := range runes {
			out[r] = sound
		}
	}
	return out
}

type nameMatcher struct {
	text     string
	defaults bool
	latin    bool
	sounds   [][]string
}

func newNameMatcher(name string, sounds []string) nameMatcher {
	m := nameMatcher{latin: true}
	for _, r := range name {
		m.latin = m.latin && r <= unicode.MaxLatin1
	}
	m.text = m.plain(name)
	if (name == defaultName || name == defaultNameB) && len(sounds) == 0 {
		m.defaults = true
		sounds = []string{defaultSounds}
	}
	known := map[string]bool{}
	for _, s := range readings {
		known[s] = true
	}
	for _, one := range sounds {
		syllables := strings.Fields(strings.ToLower(one))
		ok := len(syllables) > 1
		for _, s := range syllables {
			for _, choice := range strings.Split(s, "/") {
				ok = ok && known[choice]
			}
		}
		if !ok {
			slog.Warn("meeting: a sound of the name is not usable", "sound", one)
			continue
		}
		m.sounds = append(m.sounds, syllables)
	}
	return m
}

func (m nameMatcher) plain(text string) string {
	words := strings.Fields(strings.ToLower(text))
	if m.latin {
		return strings.Join(words, " ")
	}
	return strings.Join(words, "")
}

func (m nameMatcher) in(text string) bool {
	return m.inFor(text, nil)
}

func (m nameMatcher) inWide(text string) bool {
	return m.written(m.plain(text)) || m.sounded(text, false)
}

func (m nameMatcher) inFor(text string, speakers []string) bool {
	return m.judge(text, speakers) == matchCall
}

func (m nameMatcher) written(text string) bool {
	if m.text == "" {
		return false
	}
	if !m.latin {
		return strings.Contains(text, m.text)
	}
	word := func(r rune) bool { return r <= unicode.MaxLatin1 && (unicode.IsLetter(r) || unicode.IsDigit(r)) }
	for at := 0; ; {
		i := strings.Index(text[at:], m.text)
		if i < 0 {
			return false
		}
		at += i
		before, after := []rune(text[:at]), []rune(text[at+len(m.text):])
		if (len(before) == 0 || !word(before[len(before)-1])) && (len(after) == 0 || !word(after[0])) {
			return true
		}
		at += len(m.text)
	}
}

var nameAndYou = []string{"若即若離，", "若即若离，", "若即若離,", "若即若离,"}

var nameCommas = strings.NewReplacer(",", " ", "，", " ")

func (m nameMatcher) sounded(text string, whole bool) bool {
	if len(m.sounds) == 0 {
		return false
	}
	joined := strings.Join(strings.Fields(text), "")
	for _, heard := range nameAndYou {
		if rest, ok := strings.CutPrefix(joined, heard); ok && !whole && rest != "" && m.sounded(string([]rune(heard)[:2]), true) {
			return true
		}
	}
	if strings.ContainsAny(text, ",，") {
		parts := strings.Fields(nameCommas.Replace(text))
		if len(parts) == 2 && len([]rune(parts[0])) == 1 && len([]rune(parts[1])) == 1 {
			return false
		}
		text = strings.Join(parts, " ")
	}
	if m.defaults {
		latin := strings.ToLower(strings.Join(strings.Fields(text), " "))
		for _, spelling := range []string{"ruo ji", "ruoji"} {
			if whole && latin == spelling || !whole && (nameMatcher{text: spelling, latin: true}).written(latin) {
				return true
			}
		}
	}
	compact := notTheName.Replace(strings.Join(strings.Fields(text), ""))
	if m.defaults {
		for _, spelling := range []string{"弱琪", "若琪", "弱琦", "若琦", "弱晶", "若晶", "弱智機", "弱智机"} {
			if whole && compact == spelling || !whole && strings.Contains(compact, spelling) {
				return true
			}
		}
	}
	runes := []rune(compact)
	for _, syllables := range m.sounds {
		if whole && len(syllables) != len(runes) {
			continue
		}
		for i := 0; i+len(syllables) <= len(runes); i++ {
			ok := true
			for k := 0; ok && k < len(syllables); k++ {
				ok = strings.Contains("/"+syllables[k]+"/", "/"+readings[runes[i+k]]+"/")
			}
			if ok {
				return true
			}
		}
	}
	return false
}

var (
	callGreetings = []string{"哈囉", "哈啰", "嗨", "嘿", "喂", "餵", "欸", "誒", "哎"}
	latinGreets   = []string{"hey", "hi", "hello"}
	callPreFrames = []string{
		"問問看", "问问看", "問一下", "问一下", "問問", "问问", "請問", "请问",
		"謝謝你", "谢谢你", "謝謝", "谢谢", "感謝", "感谢", "麻煩", "麻烦",
		"請", "请", "問", "问", "讓", "让",
	}
	latinPreFrames = []string{"ask", "please", "thanks", "thank you"}
	callWeFrames   = []string{"我們", "我们"}
	callPostDirect = []string{
		"你", "妳", "您",
		"請", "请",
		"可以",
		"能不能", "能否", "能幫", "能帮", "能說", "能说", "能回答", "能介紹", "能介绍", "能說明", "能说明",
		"來說", "来说", "來回答", "来回答", "來介紹", "来介绍", "來說明", "来说明", "來講", "来讲", "來幫", "来帮", "來看", "来看", "來整理", "来整理", "來總結", "来总结", "來補充", "来补充",
		"說一下", "说一下", "說說", "说说", "說一次", "说一次", "說吧", "说吧",
		"再說", "再说", "再講", "再讲", "再回答", "再確認", "再确认",
		"有話", "有话",
		"聽得到", "听得到", "聽得見", "听得见",
		"在嗎", "在吗", "在不在",
		"幫我", "帮我", "幫忙", "帮忙", "幫我們", "帮我们",
		"講一下", "讲一下", "看一下", "查一下",
	}
	callPostVerbs = []string{
		"說明", "说明", "回答", "介紹", "介绍", "講解", "讲解", "整理", "總結", "总结", "補充", "补充", "幫", "帮",
	}
	postVerbTalkTails      = []string{"的", "得", "了", "過", "过"}
	postVerbCallTails      = []string{"一下", "一次", "看看", "吧", "給我", "给我", "給我們", "给我们", "給大家", "给大家"}
	thirdPersonStrongVerbs = []string{"昨天說", "昨天说", "上次說", "上次说", "在分享"}
	quietNegPrefixes       = []string{"沒有", "没有", "沒", "没", "別", "别", "不要", "不用"}
	quietClausePrefixes    = []string{"你", "妳", "您", "我們", "我们", "請", "请", "麻煩", "麻烦", "可以", "能不能", "先", "都", "暫時", "暂时", "現在", "现在"}
	quietEnglishPrefixes   = []string{"can you ", "could you ", "please ", "you ", "just "}
	quietOrders            = []string{
		"不用講話", "不用讲话", "不要講話", "不要讲话", "別講話", "别讲话",
		"不用講了", "不用讲了", "不要講了", "不要讲了", "別講了", "别讲了",
		"不用說話", "不用说话", "不要說話", "不要说话", "別說話", "别說話", "别说话",
		"不用說了", "不用说了", "不要說了", "不要说了", "別說了", "别说了",
		"先別說", "先别说", "先別講", "先别讲",
		"不用發言", "不用发言", "不要發言", "不要发言",
		"閉嘴", "闭嘴",
		"不要出聲", "不要出声", "不用出聲", "不用出声", "不要插話", "不要插话",
		"沒叫你", "没叫你", "沒有叫你", "没有叫你", "沒問你", "没问你", "沒有問你", "没有问你",
		"沒q你", "没q你", "沒有q你", "没有q你",
		"不用回答", "不要回答",
		"都不用說", "都不用说", "先不用說", "先不用说", "先不要說", "先不要说", "都不要說", "都不要说",
		"安靜", "安静",
		"先停一下", "先停", "停一下", "停",
	}
	quietSoftTails = []string{
		"一下", "一點", "一点", "點", "点",
		"了", "啦", "喔", "哦", "吧", "啊", "囉", "啰",
		"謝謝", "谢谢", "好嗎", "好吗", "嗎", "吗",
	}
	quietEnglishOrders = []string{
		"be quiet", "stop talking", "stop speaking", "shut up", "quiet please", "quiet",
	}
)

func isLatinWordRune(r rune) bool {
	return r <= unicode.MaxLatin1 && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

func isTwoSingleComma(text string) bool {
	if !strings.ContainsAny(text, ",，") {
		return false
	}
	parts := strings.Fields(nameCommas.Replace(text))
	return len(parts) == 2 && len([]rune(parts[0])) == 1 && len([]rune(parts[1])) == 1
}

func findLatinWordHits(masked []rune, target string) []nameHit {
	words := strings.Fields(strings.ToLower(target))
	if len(words) == 0 {
		return nil
	}
	var out []nameHit
	for i := 0; i < len(masked); i++ {
		if i > 0 && isLatinWordRune(masked[i-1]) {
			continue
		}
		pos := i
		ok := true
		for wi, w := range words {
			if wi > 0 {
				sp := pos
				for pos < len(masked) && unicode.IsSpace(masked[pos]) {
					pos++
				}
				if pos == sp {
					ok = false
					break
				}
			}
			for _, wr := range w {
				if pos >= len(masked) || unicode.ToLower(masked[pos]) != wr {
					ok = false
					break
				}
				pos++
			}
			if !ok {
				break
			}
		}
		if ok && (pos == len(masked) || !isLatinWordRune(masked[pos])) {
			out = append(out, nameHit{start: i, end: pos, strong: true, raw: masked[i:pos]})
		}
	}
	return out
}

func findHanHits(masked, target []rune) []nameHit {
	if len(target) == 0 {
		return nil
	}
	var out []nameHit
	for i := 0; i < len(masked); i++ {
		if unicode.ToLower(masked[i]) != target[0] {
			continue
		}
		pos := i + 1
		ok := true
		for k := 1; k < len(target); k++ {
			for pos < len(masked) && unicode.IsSpace(masked[pos]) {
				pos++
			}
			if pos >= len(masked) || unicode.ToLower(masked[pos]) != target[k] {
				ok = false
				break
			}
			pos++
		}
		if ok {
			out = append(out, nameHit{start: i, end: pos, strong: true, raw: masked[i:pos]})
		}
	}
	return out
}

func (m nameMatcher) findHits(text string) ([]rune, []nameHit) {
	rawRunes := []rune(text)
	masked := []rune(notTheName.Replace(text))
	twoSingleComma := isTwoSingleComma(text)
	var hits []nameHit

	if m.defaults {
		trimmedRaw := trimLeftSpace(rawRunes)
		rawStr := string(trimmedRaw)
		for _, heard := range nameAndYou {
			if rest, ok := strings.CutPrefix(rawStr, heard); ok && strings.TrimSpace(rest) != "" {
				lead := len(rawRunes) - len(trimmedRaw)
				hLen := len([]rune(heard)) - 1
				hits = append(hits, nameHit{start: lead, end: lead + hLen, strong: true, raw: rawRunes[lead : lead+hLen]})
				return rawRunes, hits
			}
		}
		if !twoSingleComma {
			for _, sp := range []string{"ruo ji", "ruoji"} {
				hits = append(hits, findLatinWordHits(masked, sp)...)
			}
		}
		for i := 0; i < len(masked); i++ {
			if i+3 <= len(masked) {
				if s3 := string(masked[i : i+3]); s3 == "弱智機" || s3 == "弱智机" {
					hits = append(hits, nameHit{start: i, end: i + 3, strong: true, raw: masked[i : i+3]})
					continue
				}
			}
			if i+2 <= len(masked) {
				switch string(masked[i : i+2]) {
				case "弱琪", "若琪", "弱琦", "若琦", "弱晶", "若晶":
					hits = append(hits, nameHit{start: i, end: i + 2, strong: true, raw: masked[i : i+2]})
					continue
				}
				s0, s1 := readings[masked[i]], readings[masked[i+1]]
				if s0 == "ruo" && s1 == "ji" {
					hits = append(hits, nameHit{start: i, end: i + 2, strong: true, raw: masked[i : i+2]})
					continue
				}
				if isWeakDefaultPair(s0, s1) {
					hits = append(hits, nameHit{start: i, end: i + 2, strong: false, s0: s0, s1: s1, raw: masked[i : i+2]})
					continue
				}
			}
			if !twoSingleComma && readings[masked[i]] == "ruo" {
				j := i + 1
				commas := 0
				for j < len(masked) && (unicode.IsSpace(masked[j]) || masked[j] == ',' || masked[j] == '，') {
					if masked[j] == ',' || masked[j] == '，' {
						commas++
					}
					j++
				}
				if j > i+1 && commas <= 1 && j < len(masked) && readings[masked[j]] == "ji" && m.sounded(text, false) {
					hits = append(hits, nameHit{start: i, end: j + 1, strong: true, raw: masked[i : j+1]})
				}
			}
		}
	} else {
		if m.text != "" {
			if m.latin {
				hits = append(hits, findLatinWordHits(masked, m.text)...)
			} else {
				hits = append(hits, findHanHits(masked, []rune(m.text))...)
			}
		}
		for _, syllables := range m.sounds {
			for i := 0; i < len(masked); i++ {
				if !strings.Contains("/"+syllables[0]+"/", "/"+readings[masked[i]]+"/") {
					continue
				}
				pos := i + 1
				ok := true
				commas := 0
				for k := 1; k < len(syllables); k++ {
					for pos < len(masked) && (unicode.IsSpace(masked[pos]) || masked[pos] == ',' || masked[pos] == '，') {
						if masked[pos] == ',' || masked[pos] == '，' {
							commas++
						}
						pos++
					}
					if pos >= len(masked) || !strings.Contains("/"+syllables[k]+"/", "/"+readings[masked[pos]]+"/") {
						ok = false
						break
					}
					pos++
				}
				if ok && (commas == 0 || (!twoSingleComma && commas <= 1 && m.sounded(text, false))) {
					hits = append(hits, nameHit{start: i, end: pos, strong: true, raw: masked[i:pos]})
				}
			}
		}
	}

	if len(hits) <= 1 {
		return masked, hits
	}
	slices.SortFunc(hits, func(a, b nameHit) int {
		if a.start != b.start {
			return a.start - b.start
		}
		if a.strong != b.strong {
			if a.strong {
				return -1
			}
			return 1
		}
		return b.end - a.end
	})
	var dedup []nameHit
	for _, h := range hits {
		if n := len(dedup); n > 0 {
			prev := &dedup[n-1]
			if h.start < prev.end {
				continue
			}
			if h.start == prev.end && prev.strong && h.strong {
				prev.end = h.end
				prev.raw = masked[prev.start:prev.end]
				continue
			}
		}
		dedup = append(dedup, h)
	}
	return masked, dedup
}

func (m nameMatcher) judge(text string, speakers []string) matchKind {
	masked, hits := m.findHits(text)
	res := matchNone
	sawMention := false
	for _, h := range hits {
		if !h.strong && matchesSpeaker(h.raw, h.s0, h.s1, speakers) {
			continue
		}
		sawMention = true
		left, right := masked[:h.start], masked[h.end:]
		if hitQuietOrder(left, right) {
			res = matchQuiet
			continue
		}
		if hitIsCall(left, right, h.strong) {
			res = matchCall
		}
	}
	if res == matchNone && sawMention {
		return matchMention
	}
	return res
}

func isWeakDefaultPair(s0, s1 string) bool {
	if s1 != "ji" && s1 != "jin" {
		return false
	}
	if s0 == "ruo" && s1 == "ji" {
		return false
	}
	return s0 == "ruo" || s0 == "luo" || s0 == "nuo" || s0 == "rou"
}

func trimRightSpace(rs []rune) []rune {
	for len(rs) > 0 && unicode.IsSpace(rs[len(rs)-1]) {
		rs = rs[:len(rs)-1]
	}
	return rs
}

func trimLeftSpace(rs []rune) []rune {
	for len(rs) > 0 && unicode.IsSpace(rs[0]) {
		rs = rs[1:]
	}
	return rs
}

func isCallPunct(r rune) bool {
	return strings.ContainsRune("，,。.？?！!、；;：:…—-~～", r)
}

func hasAnyPrefix(s string, list []string) bool {
	for _, p := range list {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func hasAnySuffix(s string, list []string) bool {
	for _, p := range list {
		if strings.HasSuffix(s, p) {
			return true
		}
	}
	return false
}

func endsWithLatinWord(left []rune, list []string) bool {
	lower := strings.ToLower(string(left))
	for _, w := range list {
		if rest, ok := strings.CutSuffix(lower, w); ok {
			rs := []rune(rest)
			if len(rs) == 0 || !isLatinWordRune(rs[len(rs)-1]) {
				return true
			}
		}
	}
	return false
}

func endsWithBoundaryGreeting(left []rune) bool {
	leftStr := string(left)
	for _, g := range callGreetings {
		if rest, ok := strings.CutSuffix(leftStr, g); ok {
			before := trimRightSpace([]rune(rest))
			if len(before) == 0 || isCallPunct(before[len(before)-1]) {
				return true
			}
		}
	}
	lower := strings.ToLower(leftStr)
	for _, g := range latinGreets {
		if rest, ok := strings.CutSuffix(lower, g); ok {
			before := trimRightSpace([]rune(rest))
			if len(before) == 0 || isCallPunct(before[len(before)-1]) {
				return true
			}
		}
	}
	return false
}

func clauseIsQuestionByMarks(clause string) bool {
	if strings.ContainsAny(clause, "?？") {
		return true
	}
	body := trimmed(clause)
	if strings.HasSuffix(body, "嗎") || strings.HasSuffix(body, "吗") || strings.HasSuffix(body, "呢") {
		return true
	}
	return asksInWords(body)
}

func postVerbCalls(right []rune, leftPre bool) bool {
	clause := firstClauseWithPunct(right)
	for _, v := range callPostVerbs {
		rest, ok := strings.CutPrefix(clause, v)
		if !ok {
			continue
		}
		if hasAnyPrefix(rest, postVerbTalkTails) {
			return false
		}
		if leftPre || trimmed(rest) == "" || hasAnyPrefix(rest, postVerbCallTails) || clauseIsQuestionByMarks(clause) {
			return true
		}
		return false
	}
	return false
}

func callFrame(left, right []rune) bool {
	left = trimRightSpace(left)
	right = trimLeftSpace(right)
	rightStr := string(right)
	rightBound := len(right) == 0 || isCallPunct(right[0])
	leftBound := len(left) == 0 || isCallPunct(left[len(left)-1])
	leftGreet := endsWithBoundaryGreeting(left)
	leftStr := string(left)
	leftPre := hasAnySuffix(leftStr, callPreFrames) || endsWithLatinWord(left, latinPreFrames)
	rightFrame := hasAnyPrefix(rightStr, callPostDirect) || postVerbCalls(right, leftPre)
	rightSayEnd := (rightStr == "說" || rightStr == "说") ||
		((strings.HasPrefix(rightStr, "說") || strings.HasPrefix(rightStr, "说")) && len(right) > 1 && isCallPunct(right[1]))
	if leftPre && rightSayEnd {
		return true
	}
	if !rightBound && !rightFrame {
		return false
	}
	if leftBound || leftGreet || leftPre {
		return true
	}
	if hasAnySuffix(leftStr, callWeFrames) && rightFrame {
		return true
	}
	return false
}

func firstClauseWithPunct(right []rune) string {
	right = trimLeftSpace(right)
	for i, r := range right {
		if isCallPunct(r) {
			return string(right[:i+1])
		}
	}
	return string(right)
}

func strongClauseAsks(clause string) bool {
	if clause == "" {
		return false
	}
	if hasAnyPrefix(clause, thirdPersonStrongVerbs) {
		return false
	}
	for _, v := range callPostVerbs {
		if _, ok := strings.CutPrefix(clause, v); ok {
			return false
		}
	}
	if rest, ok := strings.CutPrefix(clause, "的"); ok {
		return elliptical(trimmed(rest))
	}
	if asks(clause) {
		return true
	}
	body := trimmed(clause)
	if rest, ok := strings.CutPrefix(body, "米"); ok && (hasAnyPrefix(rest, callPostDirect) || rest == "說" || rest == "说") {
		return true
	}
	if strings.Contains(body, "有幾個") || strings.Contains(body, "有几个") {
		return true
	}
	return false
}

func hitIsCall(left, right []rune, strong bool) bool {
	if callFrame(left, right) {
		return true
	}
	if !strong {
		return false
	}
	left = trimRightSpace(left)
	if len(left) == 0 || isCallPunct(left[len(left)-1]) || endsWithBoundaryGreeting(left) {
		return strongClauseAsks(firstClauseWithPunct(right))
	}
	return false
}

func splitAfterClauses(right []rune) (sameClause, nextClause string) {
	right = trimLeftSpace(right)
	if len(right) == 0 {
		return "", ""
	}
	p := -1
	for i, r := range right {
		if isCallPunct(r) {
			p = i
			break
		}
	}
	if p < 0 {
		return string(right), ""
	}
	sameClause = string(right[:p])
	rest := right[p+1:]
	for len(rest) > 0 && (unicode.IsSpace(rest[0]) || isCallPunct(rest[0])) {
		rest = rest[1:]
	}
	if len(rest) == 0 {
		return sameClause, ""
	}
	end := len(rest)
	for i, r := range rest {
		if isCallPunct(r) {
			end = i + 1
			break
		}
	}
	return sameClause, string(rest[:end])
}

func prevClauseBefore(left []rune) string {
	left = trimRightSpace(left)
	if len(left) == 0 || !isCallPunct(left[len(left)-1]) {
		return ""
	}
	for len(left) > 0 && (unicode.IsSpace(left[len(left)-1]) || isCallPunct(left[len(left)-1])) {
		left = left[:len(left)-1]
	}
	if len(left) == 0 {
		return ""
	}
	start := 0
	for i := len(left) - 1; i >= 0; i-- {
		if isCallPunct(left[i]) {
			start = i + 1
			break
		}
	}
	return strings.TrimSpace(string(left[start:]))
}

func onlySoftTails(s string) bool {
	s = trimmed(s)
	for s != "" {
		matched := false
		for _, tail := range quietSoftTails {
			if rest, ok := strings.CutPrefix(s, tail); ok {
				s = rest
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func clauseIsQuietOrder(clause string) bool {
	if clause == "" || strings.ContainsAny(clause, `「」『』“”‘’"`) || strings.Count(clause, "'") >= 2 {
		return false
	}
	cleaned := strings.Map(func(r rune) rune {
		if isCallPunct(r) {
			return ' '
		}
		return unicode.ToLower(r)
	}, clause)
	norm := strings.Join(strings.Fields(cleaned), " ")
	if norm == "" {
		return false
	}
	en := norm
	for {
		changed := false
		for _, p := range quietEnglishPrefixes {
			if rest, ok := strings.CutPrefix(en, p); ok && rest != "" {
				en = strings.TrimSpace(rest)
				changed = true
				break
			}
		}
		if rest, ok := strings.CutSuffix(en, " please"); ok && rest != "" {
			en = strings.TrimSpace(rest)
			changed = true
		}
		if !changed {
			break
		}
	}
	for _, q := range quietEnglishOrders {
		if en == q {
			return true
		}
	}
	compact := strings.ReplaceAll(norm, " ", "")
	matchesExact := func(s string) bool {
		for _, q := range quietOrders {
			if rest, ok := strings.CutPrefix(s, q); ok && onlySoftTails(rest) {
				return true
			}
		}
		return false
	}
	if matchesExact(compact) {
		return true
	}
	for {
		changed := false
		for _, p := range quietClausePrefixes {
			if rest, ok := strings.CutPrefix(compact, p); ok && rest != "" {
				compact = rest
				changed = true
				break
			}
		}
		if !changed {
			break
		}
		if matchesExact(compact) {
			return true
		}
	}
	return false
}

func hitQuietOrder(left, right []rune) bool {
	left = trimRightSpace(left)
	leftStr := string(left)
	leftOK := len(left) == 0 || isCallPunct(left[len(left)-1]) || endsWithBoundaryGreeting(left) ||
		hasAnySuffix(leftStr, callPreFrames) || endsWithLatinWord(left, latinPreFrames) ||
		hasAnySuffix(leftStr, quietNegPrefixes)
	if !leftOK {
		return false
	}
	sameClause, nextClause := splitAfterClauses(right)
	if sameClause != "" {
		if clauseIsQuietOrder(sameClause) {
			return true
		}
		if (strings.HasPrefix(sameClause, "你") || strings.HasPrefix(sameClause, "妳") || strings.HasPrefix(sameClause, "您")) && clauseIsQuietOrder(nextClause) {
			return true
		}
	} else if clauseIsQuietOrder(nextClause) {
		return true
	}
	if !asksTheBot(right) {
		prev := prevClauseBefore(left)
		if prev != "" && !namesSomeoneAsAddress(prev) && !calledForm([]rune(afterOpeners(prev))) && clauseIsQuietOrder(prev) {
			return true
		}
	}
	return false
}

var (
	quietTagEndings = words("好嗎|好吗|可以嗎|可以吗|好不好|聽到了嗎|听到了吗|聽到嗎|听到吗|知道了嗎|知道了吗|知道嗎|知道吗|懂了嗎|懂了吗|懂嗎|懂吗|行嗎|行吗|行不行|可不可以|ok嗎|ok吗|明白嗎|明白吗|了解嗎|了解吗|清楚嗎|清楚吗|懂不懂|這樣可以了嗎|这样可以了吗")
	hushWords       = words("安靜|安静|閉嘴|闭嘴|靜音|静音|小聲|小声|吵|鬧|闹|插嘴|插話|插话|打斷|打断|聽|听|停一下|先停|停下|不要|夠了|够了|別再|别再|別一直|别一直|拜託|拜托|分鐘|分钟|一點時間|一点时间|幫幫忙|帮帮忙|幫個忙|帮个忙|quiet|shut|stop|talk|hear|listen|enough|wait")
	scoldWords      = words("說完|说完|講完|讲完|回答完|在說|在说|在講|在讲|講話|讲话|說話|说话|多話|多话|講多久|讲多久|說多久|说多久|說了不|说了不|講到哪|讲到哪|說到哪|说到哪|聽不懂|问你|問你|煩不煩|烦不烦|煩死|烦死|很煩|很烦|怎麼又|怎么又|怎麼還|怎么还|幹嘛|干嘛|搞什麼|搞什么|沒完|没完|毛病|禮貌|礼貌|尊重|別人|别人|要我|下一位|understand|clear")
	botQuestions    = words("你覺得|你觉得|你認為|你认为|你建議|你建议|你怎麼看|你怎么看|你知道|你了解|你有什麼|你有什么|你有沒有|你有没有")
	speakVerbs      = words("說|说|講|讲|發言|发言|說吧|说吧|講吧|讲吧|說一下|说一下|講一下|讲一下")
	taskVerbs       = words("回答|總結|总结")
)

func asksTheBot(right []rune) bool {
	stops := func(r rune) bool { return strings.ContainsRune("。.！!；;", r) }
	isGap := func(r rune) bool { return isCallPunct(r) || unicode.IsSpace(r) }
	tail := strings.ToLower(string(right))
	for {
		clause := strings.TrimLeftFunc(tail, isGap)
		if strings.ContainsFunc(tail[:len(tail)-len(clause)], stops) || clause == "" || namesSomeoneAsAddress(clause) {
			return false
		}
		end := strings.IndexFunc(clause, isCallPunct)
		if end < 0 {
			end = len(clause)
		}
		tail = clause[end:]
		clause = strings.TrimSpace(clause[:end])
		if forOthers(clause) {
			return false
		}
		if clauseAsksTheBot(clause, strings.HasPrefix(tail, "？") || strings.HasPrefix(tail, "?")) {
			return true
		}
	}
}

func clauseAsksTheBot(clause string, marked bool) bool {
	body, addressed := clause, false
	for {
		rest, ok := cutAny(body, words("你|妳|您|請|请|麻煩|麻烦"))
		if !ok {
			break
		}
		body, addressed = strings.TrimSpace(rest), true
	}
	if task, ok := cutAny(body, words("幫我|帮我")); ok {
		for more := true; more; {
			task, more = cutAny(strings.TrimSpace(task), quietClausePrefixes)
		}
		return !hasStart(task, hushWords) && !clauseIsQuietOrder(task)
	}
	if has(strings.ReplaceAll(clause, "要不要", ""), hushWords) {
		return false
	}
	if addressed {
		turn, _ := cutAny(body, words("先|來|来"))
		rest, ok := cutAny(turn, taskVerbs)
		if slices.Contains(speakVerbs, turn) || ok && !hasStart(rest, words("完|了|的|得|太|錯|错|過|过")) {
			return true
		}
	}
	if rest, ok := cutAny(body, words("繼續|继续")); ok && !addressed && onlySoftTails(rest) {
		return false
	}
	if requested(clause) {
		return true
	}
	if marked {
		clause += "？"
	}
	if has(clause, scoldWords) || !asks(clause) {
		return false
	}
	clause = strings.TrimRight(clause, "？啦嘛啊呀喔哦")
	body = clause
	for {
		if slices.Contains(quietTagEndings, body) || hasStart(body, words("讓我|让我")) {
			return false
		}
		rest, ok := cutAny(body, quietClausePrefixes)
		if !ok {
			break
		}
		body = strings.TrimSpace(rest)
	}
	if strings.ContainsAny(clause, "你妳您") {
		shape, ok := cutAny(strings.NewReplacer("妳", "你", "您", "你").Replace(afterOpeners(clause)), botQuestions)
		return ok && !strings.Contains(shape, "你") || has(clause, words("幫我|帮我"))
	}
	for _, tag := range quietTagEndings {
		if rest, ok := strings.CutSuffix(body, tag); ok {
			if strings.HasPrefix(rest, "等") && !asks(rest) {
				return false
			}
			break
		}
	}
	if rest, ok := strings.CutPrefix(body, "等"); ok && onlySoftTails(strings.TrimPrefix(rest, "等")) {
		return false
	}
	return len([]rune(strings.TrimRight(body, "嗎吗呢了"))) >= 4
}

func isBareQuietOrder(text string) bool {
	return clauseIsQuietOrder(text)
}

func matchesSpeaker(cand []rune, s0, s1 string, speakers []string) bool {
	if len(speakers) == 0 {
		return false
	}
	exact := string(cand)
	latinSpaced := s0 + " " + s1
	latinJoined := s0 + s1
	for _, sp := range speakers {
		if sp == "" {
			continue
		}
		if strings.Contains(sp, exact) {
			return true
		}
		rs := []rune(sp)
		for i := 0; i+1 < len(rs); i++ {
			if readings[rs[i]] == s0 && readings[rs[i+1]] == s1 {
				return true
			}
		}
		lower := strings.ToLower(strings.Join(strings.Fields(sp), " "))
		if (nameMatcher{text: latinSpaced, latin: true}).written(lower) || (nameMatcher{text: latinJoined, latin: true}).written(lower) {
			return true
		}
	}
	return false
}
