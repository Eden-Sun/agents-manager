package introline

import (
	"strings"
	"time"
	"unicode"
)

const (
	Late    = 15 * time.Second
	CutLate = 5 * time.Second

	Repeat  = "請把你剛才的回答再說一次。"
	Sharing = "你的投影片已經開始分享。"
	Stopped = "你的投影片已經停止分享。"

	Rules = "只說台灣的用詞。投影片由使用者操作，你不能換頁或停止分享。"

	opening      = "在這場會議裡，"
	naming       = "你的名字是"
	leastOpening = 4
	stray        = 1
	leastRun     = 6
)

var (
	script = strings.NewReplacer(
		"這", "这", "場", "场", "會", "会", "議", "议", "裡", "里", "裏", "里", "雞", "鸡", "麼", "么", "誰", "谁", "嗎", "吗",
		"請", "请", "聲", "声", "臺", "台", "灣", "湾", "說", "说", "話", "话", "語", "语", "氣", "气", "講", "讲",
		"溫", "温", "輕", "轻", "軟", "软", "調", "调", "線", "线", "點", "点", "簡", "简", "體", "体", "風", "风",
		"國", "国", "華", "华", "別", "别", "讓", "让", "給", "给", "樣", "样", "個", "个", "們", "们", "時", "时",
		"陸", "陆", "詞", "词", "發", "发", "靜", "静", "換", "换", "頁", "页", "間", "间", "現", "现", "經", "经", "開", "开", "來", "来", "沒", "没", "對", "对", "與", "与", "為", "为", "從", "从", "還", "还", "剛", "刚", "過", "过", "進", "进",
	)
	questions = []string{"什么", "谁", "吗"}
)

func clean(s string) string {
	s = strings.NewReplacer("[[", "", "]]", "").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

func Sentence(name, style string) string {
	base := opening + naming + clean(name) + "。"
	style = clean(style)
	if style == "" {
		return base + Rules
	}
	if !strings.HasSuffix(style, "。") && !strings.HasSuffix(style, ".") && !strings.HasSuffix(style, "！") && !strings.HasSuffix(style, "!") {
		style += "。"
	}
	return base + style + Rules
}

func isBreak(r rune) bool { return strings.ContainsRune("，。,.！!？?；;、", r) }

func clauses(s string) (out [][]rune) {
	for _, c := range strings.FieldsFunc(s, isBreak) {
		if p := plain(c); len(p) > 0 {
			out = append(out, p)
		}
	}
	return out
}

func isRun(got []rune, parts [][]rune, least int, fromStart bool) bool {
	for i := range parts {
		var want []rune
		for _, part := range parts[i:] {
			want = append(want, part...)
			tol := len(want) / 8
			same := common(want, got)
			if len(want) >= least && (len(want) >= 2*8 || len(got) == len(want)) && len(want)-same <= tol && len(got)-same <= tol {
				return true
			}
		}
		if fromStart {
			break
		}
	}
	return false
}

func plain(s string) []rune {
	return []rune(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, script.Replace(s)))
}

func Is(name, style, text string) bool {
	got, called, wantStyle := plain(text), plain(name), plain(style)
	for _, asks := range questions {
		if strings.Contains(string(got), asks) && !strings.Contains(string(called), asks) && !strings.Contains(string(wantStyle), asks) {
			return false
		}
	}
	parts := append(clauses(style), clauses(Rules)...)
	if before, after, found := strings.Cut(string(got), naming); found {
		lead, tail := []rune(before), []rune(after)
		same := common(plain(opening), lead)
		if same >= leastOpening && len(lead)-same <= stray && len(tail) > 0 {
			if len(tail) <= len(called)+stray {
				return true
			}
			for k := 1; k <= min(len(tail)-1, len(called)+stray); k++ {
				if isStylePart(tail[k:], wantStyle) || isRun(tail[k:], parts, 1, true) {
					return true
				}
			}
		}
	}
	return isStylePart(got, wantStyle) || isRun(got, parts, leastRun, false)
}

func IsRepeat(text string) bool {
	return isStylePart(plain(text), plain(Repeat))
}

const (
	shortest = 2
	margin   = 3
)

func Spoken(sentence string, played, total int) int {
	n := len(plain(sentence))
	return min(n, n*played/max(total, 1)+margin)
}

func IsShare(sentence, text string, cut int) bool {
	got, want := plain(text), plain(sentence)
	if cut > 0 {
		return len(got) >= shortest && len(got) <= min(cut, len(want)-1) && strings.HasPrefix(string(want), string(got))
	}
	return len(got) == len(want) && len(want)-common(want, got) <= 1
}

func AfterCutShare(sentence, text string, cut int) (string, bool) {
	got, want := plain(text), plain(sentence)
	n := 0
	for n < min(len(got), len(want)) && got[n] == want[n] {
		n++
	}
	if n < max(shortest, cut-2*margin) || n > cut || n == len(got) {
		return text, false
	}
	for i, r := range text {
		if n == 0 {
			return strings.TrimLeftFunc(text[i:], func(r rune) bool { return isBreak(r) || unicode.IsSpace(r) }), true
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			n--
		}
	}
	return text, false
}

func Glued(text string) bool {
	before, _, found := strings.Cut(string(plain(text)), naming)
	if !found {
		return false
	}
	lead, open := []rune(before), plain(opening)
	return len(lead) == 0 || common(open, lead[max(0, len(lead)-len(open)-stray):]) >= leastOpening
}

func isStylePart(got, want []rune) bool {
	if len(want) == 0 || len(got) == 0 {
		return false
	}
	same := common(want, got)
	tol := len(want) / 4
	if len(want) >= 4 && tol < 1 {
		tol = 1
	}
	return len(want)-same <= tol && len(got)-same <= tol
}

func common(a, b []rune) int {
	row := make([]int, len(b)+1)
	for _, x := range a {
		diagonal := 0
		for i, y := range b {
			up := row[i+1]
			if row[i+1] = max(up, row[i]); x == y {
				row[i+1] = diagonal + 1
			}
			diagonal = up
		}
	}
	return row[len(b)]
}
