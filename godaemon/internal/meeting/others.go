package meeting

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var (
	pet        = words("阿拉|小數|小数|小心|小時|小时|小型|小部|小組|小组|小計|小计|小結|小结|小幅|小額|小额|小於|小于|小聲|小声|老實|老实|老是|老樣|老样|老舊|老旧|老早|老客|老家")
	titles     = words("哥|姐|總|总|董|經理|经理|老師|老师|主任|先生|小姐|律師|律师|博士|教授|醫師|医师")
	notTitled  = words("匯總|汇总|彙總|加總|加总")
	toEveryone = words("你們|你们|還有幾位|还有几位|還有誰|还有谁|誰要先|谁要先|還有人|还有人|有沒有人|有没有人|any questions|who wants|you guys")
	roomNames  = words("大家|各位|我們|我们|咱們|咱们|有人")
	objectOf   = words("幫|帮|給|给|跟|告訴|告诉|替|讓|让|對|对")
	soundCheck = words("聽得到|听得到|聽得見|听得见|聽得清|听得清|有聲音|有声音|看得到|看得見|看得见|畫面有|画面有|有畫面|有画面|can you hear|can you see|are you seeing|is my screen|hear me|see my")
	greetings  = words("新年快樂|新年快乐|週末愉快|周末愉快|再見|再见|拜拜|早安|午安|晚安|大家好|辛苦了|goodbye|bye|happy new year|good morning|see you")
	directed   = words("你|您|可以|幫|帮|來|来|要|有|看|覺得|觉得|說|说")
	following  = words("那|然後|然后|所以|還有|还有|另外")
)

var (
	englishRoom = regexp.MustCompile(`\b(we|somebody|someone|anyone|anybody|everyone|everybody)\b`)
	device      = regexp.MustCompile(`麥克風|麦克风|聲音|声音|畫面|画面|螢幕|荧幕|屏幕|連線|连线|網路|网络|網絡|\bmic\b|microphone|\bsound\b|\baudio\b|\bpicture\b|\bscreen\b|\bconnection\b|\bvideo\b`)
	deviceState = regexp.MustCompile(`正常|有|好|聽|听|看|\b(work|working|share|shared|see|hear|ok|okay|up)\b`)
	chinesePage = regexp.MustCompile(`^(麻煩|麻烦|請|请|可不可以|可以|能不能|幫我|帮我|幫忙|帮忙|再|你|妳)*((切換|切换|翻|切|換|换|跳|轉|转|移|回|往|到|看)(到|回|至)?)*(((下|上|前|後|后)(一|兩|两)?|第[0-9一二兩两三四五六七八九十百]+|首|最後一|最后一)(頁|页|張|张)(投影片|簡報|简报)?|首頁|首页|(下|上)(一)?個投影片|(往下|往上|往前|往後|往后)(翻|移|捲|卷|滑)?)(一點|一点|一下)?(吧|好嗎|好吗|嗎|吗|謝謝|谢谢)?$|^(麻煩|麻烦|請|请|可不可以|可以|能不能|幫我|帮我|幫忙|帮忙|再|你|妳)*(翻|換|换|切換|切换|切)(頁|页|投影片)(一下)?(吧|好嗎|好吗|嗎|吗|謝謝|谢谢)?$`)
	englishPage = regexp.MustCompile(`^(please )?((can|could|would|will) you )?(please )?((go|move|switch|turn|skip|flip|jump|head)( (back|forward|ahead|over|on))?( to)? )?(the )?((next|previous|last|first|this) (slide|page)|(one )?(slide|page)( [0-9]+)?|go back)( please)?$`)
)

func turnsPage(clause string) bool {
	clause = afterOpeners(clause)
	return chinesePage.MatchString(clause) || englishPage.MatchString(clause)
}

func toTheRoom(text string) bool {
	if has(text, toEveryone) || englishRoom.MatchString(text) {
		return true
	}
	for _, name := range roomNames {
		parts := strings.Split(text, name)
		for i, after := range parts[1:] {
			before := parts[i]
			if !strings.HasPrefix(after, "的") && !slices.ContainsFunc(objectOf, func(w string) bool { return strings.HasSuffix(before, w) }) {
				return true
			}
		}
	}
	return false
}

func has(text string, list []string) bool {
	return slices.ContainsFunc(list, func(w string) bool { return strings.Contains(text, w) })
}

func hasStart(text string, list []string) bool {
	_, ok := cutAny(text, list)
	return ok
}

func calledForm(runes []rune) bool {
	if len(runes) < 2 || !unicode.Is(unicode.Han, runes[0]) || !unicode.Is(unicode.Han, runes[1]) {
		return false
	}
	start := string(runes[:min(3, len(runes))])
	if hasStart(start, pet) || hasStart(start, notTitled) {
		return false
	}
	if strings.ContainsRune("阿小老", runes[0]) && !strings.ContainsRune("的了是有在要會会這这那哪什怎", runes[1]) {
		return true
	}
	return !slices.Contains(notAName, runes[0]) && slices.ContainsFunc(titles, func(t string) bool { return strings.HasPrefix(string(runes[1:]), t) })
}

func forOthers(text string) bool {
	whole := trimmed(strings.ToLower(text))
	rest := afterOpeners(text)
	if toTheRoom(whole) || has(whole, soundCheck) || device.MatchString(whole) && deviceState.MatchString(whole) || slices.ContainsFunc(clauses(text), turnsPage) || has(whole, greetings) {
		return true
	}
	if strings.HasPrefix(rest, "只剩") && asks(text) {
		return true
	}
	return calledForm([]rune(rest)) && !strings.HasPrefix(rest, "老闆") && !strings.HasPrefix(rest, "老板")
}

func elliptical(whole string) bool {
	body, ok := strings.CutSuffix(whole, "呢")
	if !ok {
		return false
	}
	if hasStart(body, following) {
		return !strings.ContainsAny(strings.NewReplacer("還有", "", "还有", "", "現在", "", "现在", "").Replace(body), "在沒没才早還还先了正")
	}
	if strings.ContainsAny(body, "我他她它在還还沒没才正就很都已早") {
		return false
	}
	return strings.ContainsAny(body, "你妳您") || len([]rune(body)) <= 6 && !strings.ContainsAny(body, "好可不了的是有")
}
