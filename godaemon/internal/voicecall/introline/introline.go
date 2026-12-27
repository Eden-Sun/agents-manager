package introline

import (
	"strings"
	"time"
	"unicode"
)

const (
	Late = 15 * time.Second

	opening  = "在這場會議裡，"
	naming   = "你的名字是"
	named    = "名字是"
	leastOf5 = 3
	leastOf3 = 2
	extra    = 4
	stray    = 2
)

var (
	script    = strings.NewReplacer("這", "这", "場", "场", "會", "会", "議", "议", "裡", "里", "裏", "里", "雞", "鸡", "麼", "么", "誰", "谁", "嗎", "吗")
	questions = []string{"什么", "谁", "吗"}
)

func Sentence(name string) string {
	name = strings.NewReplacer("[[", "", "]]", "").Replace(name)
	return opening + naming + strings.Join(strings.Fields(name), " ") + "。"
}

func plain(s string) []rune {
	return []rune(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, script.Replace(s)))
}

func Is(name, text string) bool {
	want, got, called := plain(Sentence(name)), plain(text), plain(name)
	for _, asks := range questions {
		if strings.Contains(string(got), asks) && !strings.Contains(string(called), asks) {
			return false
		}
	}
	if same := common(want, got); 5*same >= leastOf5*len(want) && common([]rune(named), got) >= leastOf3 && len(got)-same <= len(want)-same+extra {
		return true
	}
	before, after, found := strings.Cut(string(got), naming)
	lead, heard := []rune(before), len([]rune(after))
	return found && len(lead)-common(plain(opening), lead) <= stray && heard > 0 && heard <= len(called)+extra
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
