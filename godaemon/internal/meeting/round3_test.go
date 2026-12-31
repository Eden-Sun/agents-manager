package meeting

import (
	"testing"
	"time"
)

func TestEveryOnsetOfAHoldIsJudged(t *testing.T) {
	const ms = time.Millisecond
	talk := func(s *scene) { s.said("", "我覺得不用") }
	follow := func(s *scene) { s.said("", "那下一個呢") }
	sound := func(s *scene, mark byte) { s.sound(mark, 200*ms) }
	gap := func(s *scene) { s.quiet(350 * ms) }
	dropped := lengths{1: second, 9: second}
	secondOnly := lengths{1: second, 3: 200 * ms, 9: second}
	both := lengths{1: second, 2: 200 * ms, 3: 200 * ms, 9: second}
	type step = func(*scene)
	a, b := func(s *scene) { sound(s, 2) }, func(s *scene) { sound(s, 3) }
	for name, c := range map[string]struct {
		steps []step
		want  lengths
	}{
		"talk between, late":                {[]step{a, gap, talk, gap, b, follow}, dropped},
		"talk between, no gap before it":    {[]step{a, talk, gap, b, follow}, dropped},
		"talk before the first, late":       {[]step{talk, gap, a, gap, b, follow}, dropped},
		"talk after the second, late":       {[]step{a, gap, b, gap, talk, follow}, dropped},
		"talk after the second, at once":    {[]step{a, gap, b, talk, follow}, dropped},
		"talk before and between":           {[]step{talk, a, gap, talk, b, follow}, dropped},
		"talk during the first":             {[]step{a, talk, a, gap, b, follow}, lengths{1: second, 9: second}},
		"talk between, follow-up early":     {[]step{a, gap, talk, follow, gap, b}, secondOnly},
		"talk before, follow-up early":      {[]step{talk, a, follow, gap, b}, secondOnly},
		"talk before, follow-up first":      {[]step{talk, follow, a, gap, b}, both},
		"two talks between":                 {[]step{a, gap, talk, talk, b, follow}, dropped},
		"three sounds, talk after first":    {[]step{a, gap, talk, b, gap, b, follow}, dropped},
		"no talk, late":                     {[]step{a, gap, b, follow}, both},
		"no talk, follow-up between":        {[]step{a, gap, follow, b}, both},
		"talk between, then a call by name": {[]step{a, gap, talk, b, func(s *scene) { s.said("", "弱雞") }}, both},
		"talk before, then a call by name":  {[]step{talk, a, gap, b, func(s *scene) { s.said("", "弱雞") }}, both},
		"talk between, no follow-up":        {[]step{a, gap, talk, b}, dropped},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, SpeakCalled)
			called(s)
			for _, step := range c.steps {
				step(s)
			}
			s.quiet(2 * second)
			s.said("", "那下一個呢")
			s.reply(9, second)
			s.heard(c.want)
		})
	}
}

var requestsOfOthers = []string{
	"請款流程下週處理", "請購單已經送出", "請假三天", "請客的是老闆", "請大家喝水", "請他明天過來", "請她先報告", "請病假的人很多", "請領費用很麻煩", "請託很多人",
	"请款流程下周处理", "请他明天过来", "請人處理就好", "請外包做比較快", "請益一下前輩",
	"please pay the invoice today", "could you book the meeting room", "can you sign the form", "one more thing we are late", "again we missed the date",
	"more people joined this week", "we tried again and failed", "one more week should do", "please welcome our new hire", "would you believe it",
}

var requestsOfTheBot = []string{
	"請說", "請講", "請解釋一下", "請整理重點", "請幫我看", "請給個建議", "請列出來", "請比較兩者", "請重複", "請翻譯", "請總結", "請補充", "請回答", "請告訴我",
	"請再說一次", "請你說明", "麻煩說一下", "请解释", "please summarize", "could you say more", "can you explain it", "would you repeat that",
	"please tell me the cost", "one more time", "again please", "could you please list them", "more details please",
}

var pageOrders = []string{
	"翻下一頁", "切下一頁", "換下一頁", "跳下一頁", "到下一頁", "往下一頁", "回上一頁", "翻到下一張", "跳到下一張投影片", "切換到第三頁", "移到最後一頁", "轉到首頁",
	"請翻到下一頁", "麻煩切到上一頁", "可以翻下一頁嗎", "幫我換下一張", "麻煩你往下翻", "請切換投影片", "go to the next slide", "move to the next page",
	"switch to slide 3", "turn the page", "skip this slide", "skip to page 5", "could you move to the next slide", "please switch to the previous page",
	"can you go back one slide please", "flip to the last page", "jump to slide 2",
}

var pageTalkForTheBot = []string{
	"翻下一頁會看到什麼？", "跳到第三頁的結論是什麼？", "換頁之後成本是多少？", "切到下一頁的原因是什麼？", "請解釋下一頁", "請整理上一頁的重點",
	"請比較上一頁和下一頁", "what is on slide 3?", "why did they skip this slide?", "can you explain the next slide", "please summarize the previous page",
	"下一頁的風險有哪些？", "移到最後一頁是為什麼？", "第三頁在講什麼？", "幫我整理下一頁",
}

func TestRequestsAndPageOrders(t *testing.T) {
	for name, list := range map[string][]string{"others": requestsOfOthers, "page order": pageOrders} {
		for _, text := range list {
			if admits(text) {
				t.Errorf("%s admitted %q", name, text)
			}
		}
	}
	for name, list := range map[string][]string{"request": requestsOfTheBot, "page talk": pageTalkForTheBot} {
		for _, text := range list {
			if !admits(text) {
				t.Errorf("%s lost %q", name, text)
			}
		}
	}
}
