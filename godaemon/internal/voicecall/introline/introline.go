package introline

import (
	"strings"
	"time"
	"unicode"
)

const (
	Late = 15 * time.Second

	Repeat = "請把你剛才的回答再說一次。"

	opening      = "在這場會議裡，"
	naming       = "你的名字是"
	leastOpening = 4
	stray        = 1
)

var (
	script = strings.NewReplacer(
		"這", "这", "場", "场", "會", "会", "議", "议", "裡", "里", "裏", "里", "雞", "鸡", "麼", "么", "誰", "谁", "嗎", "吗",
		"請", "请", "聲", "声", "臺", "台", "灣", "湾", "說", "说", "話", "话", "語", "语", "氣", "气", "講", "讲",
		"溫", "温", "輕", "轻", "軟", "软", "調", "调", "線", "线", "點", "点", "簡", "简", "體", "体", "風", "风",
		"國", "国", "華", "华", "別", "别", "讓", "让", "給", "给", "樣", "样", "個", "个", "們", "们", "時", "时",
		"間", "间", "來", "来", "沒", "没", "對", "对", "與", "与", "為", "为", "從", "从", "還", "还", "剛", "刚", "過", "过", "進", "进",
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
		return base
	}
	if !strings.HasSuffix(style, "。") && !strings.HasSuffix(style, ".") && !strings.HasSuffix(style, "！") && !strings.HasSuffix(style, "!") {
		style += "。"
	}
	return base + style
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
	if before, after, found := strings.Cut(string(got), naming); found {
		lead, tail := []rune(before), []rune(after)
		same := common(plain(opening), lead)
		if same >= leastOpening && len(lead)-same <= stray && len(tail) > 0 {
			if len(tail) <= len(called)+stray {
				return true
			}
			if len(wantStyle) > 0 {
				limit := min(len(tail)-1, len(called)+stray)
				for k := 1; k <= limit; k++ {
					if isStylePart(tail[k:], wantStyle) {
						return true
					}
				}
			}
		}
	}
	return isStylePart(got, wantStyle)
}

func IsRepeat(text string) bool {
	return isStylePart(plain(text), plain(Repeat))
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
