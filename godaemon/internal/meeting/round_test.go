package meeting

import (
	"testing"
	"time"
)

var statementsWithQuestionWords = []string{
	"我知道誰負責", "这就是为什么我反对", "What we need is a break", "我知道為什麼", "他說多少都沒關係", "我們昨天討論過什麼時候上線",
	"這就是怎麼做的方式", "看多少人報名再決定", "決定權在誰手上很清楚", "取決於什麼時候拿到資料", "公司說幾點開會就幾點開會", "我不確定哪個版本比較新",
	"他們已經解釋過為何延後上線這件事", "那就是為什麼我們延期", "目前還在評估如何處理這批退貨的問題", "我覺得這樣好不好都可以接受", "他想知道有沒有折扣",
	"報告裡寫了幾個月以來誰簽過名", "What he said was wrong", "how we did it last year was fine", "why we chose it is in the report",
	"when we shipped it everything broke", "where we are now is fine", "which means we are late", "who knows the answer is irrelevant",
}

var questionsStillForTheBot = []string{
	"誰負責", "為什麼會這樣", "怎麼處理", "有沒有替代方案", "成本是多少", "幾點開始", "這樣好不好", "請問這個部分大概什麼時候可以完成",
	"這個專案的預算大概是多少錢？", "小心一點的做法是什麼？", "你明天可以把這份資料整理好給我嗎", "what is the plan", "what about the budget",
	"how does that work", "why not", "why", "how much is it", "what's the risk", "where is the file", "when can it ship", "請說明", "再說一次", "tell me more",
}

var roomTalk = []string{
	"我們先休息好不好？", "麦克风正常吗？", "Can somebody share their screen?", "我們要不要先吃飯？", "咱們幾點結束？", "大家覺得怎麼樣？",
	"各位還有問題嗎？", "有人可以幫忙記一下嗎？", "麥克風有聲音嗎？", "聲音聽起來正常嗎？", "畫面看起來正常嗎？", "螢幕有分享出來嗎？", "連線還好嗎？",
	"網路是不是不太好？", "屏幕能看到吗？", "咱们开始好吗？", "Can we take a break?", "Does anyone have questions?", "Is everyone here?",
	"Should we start now?", "Is the microphone working?", "Is my audio ok?", "Can somebody hear the sound?", "Is the video working?",
	"Is the connection okay?", "Are we done for today?",
}

var oursForTheBot = []string{
	"我們的預算多少？", "我们的进度如何？", "我們的風險有哪些？", "幫我們整理一下", "請幫我們說明", "大家的意見怎麼整合？", "我們的下一步是什麼？",
	"我們的成本是多少？", "告訴我們結論", "給我們一個建議", "我們的期限是幾號？", "我們的方案可行嗎？", "咱們的目標是什麼？", "各位的回饋怎麼處理？",
	"我们的版本对不对？", "我們的客戶有多少？",
}

var pageCommands = []string{
	"下一頁", "請換到下一頁", "回到第三頁", "next slide please", "上一頁", "回上一頁", "麻煩下一頁", "翻到第五頁", "换页", "往下一點",
	"跳到第十頁", "下一页，谢谢", "可以下一頁嗎？", "幫我換頁", "previous page", "go back please", "can you go to the next slide", "please next page",
}

var pageQuestions = []string{
	"上一頁的數字怎麼算？", "下一頁在講什麼？", "第三頁的結論是什麼？", "往下降多少？", "下一頁的重點是什麼？", "回到第三頁的那張圖怎麼看？",
	"上一页的数字对不对？", "換頁之後的預算是多少？", "翻頁前那個風險是什麼？", "跳到第五頁會漏掉什麼？", "往上漲多少？", "what is on the next slide?",
	"can you explain the previous page?", "how does the next page change it?", "why did they go back to that plan?", "下一頁的數字是什麼意思？",
	"請解釋上一頁的圖",
}

func admits(text string) bool {
	s := &scene{v: newVoice(newNameMatcher(defaultName, nil)), now: time.Unix(1000, 0)}
	s.v.fresh = false
	s.v.set(SpeakCalled, s.now)
	s.v.followUntil = s.now.Add(followUpWindow)
	s.said("", text)
	return !s.v.admitted.IsZero()
}

func TestStructureOfAFollowUp(t *testing.T) {
	for name, list := range map[string][]string{"statement": statementsWithQuestionWords, "room": roomTalk, "page command": pageCommands, "bare": {"大華？", "志偉？", "阿德？", "預算？"}} {
		for _, text := range list {
			if admits(text) {
				t.Errorf("%s admitted %q", name, text)
			}
		}
	}
	for name, list := range map[string][]string{"question": questionsStillForTheBot, "ours": oursForTheBot, "page question": pageQuestions} {
		for _, text := range list {
			if !admits(text) {
				t.Errorf("%s lost %q", name, text)
			}
		}
	}
}

func TestSoundHeldAfterOtherTalkStaysDropped(t *testing.T) {
	const ms = time.Millisecond
	talk := []string{
		"我覺得不用", "好的", "嗯", "我知道誰負責", "下一頁", "大家早安", "聽得到嗎", "小明，你有空嗎", "我們先休息好不好？", "我在開會呢",
		"that is fine", "we shipped it", "阿德。", "拜拜", "還有誰要報？", "這個月先這樣",
	}
	for _, other := range talk {
		s := newScene(t, SpeakCalled)
		called(s)
		s.said("", other)
		s.quiet(500 * ms)
		s.sound(2, 400*ms)
		s.said("", "那下一個呢")
		s.sound(2, 400*ms)
		s.reply(3, second)
		s.heard(lengths{1: second, 3: second})
		if t.Failed() {
			t.Fatal(other)
		}
	}
	for name, play := range map[string]func(*scene){
		"a late caption still releases": func(s *scene) {
			called(s)
			s.sound(2, 400*ms)
			s.said("", "那下一個呢")
			s.sound(2, 400*ms)
			s.heard(lengths{1: second, 2: 800 * ms})
		},
		"talk before the last sound does not count": func(s *scene) {
			s.said("", "弱雞")
			s.sound(1, 500*ms)
			s.said("", "我覺得不用")
			s.sound(1, 500*ms)
			s.quiet(2 * second)
			s.sound(2, 400*ms)
			s.said("", "那下一個呢")
			s.sound(2, 400*ms)
			s.heard(lengths{1: second, 2: 800 * ms})
		},
		"a call by name releases": func(s *scene) {
			called(s)
			s.said("", "我覺得不用")
			s.sound(2, 400*ms)
			s.said("", "弱雞")
			s.sound(2, 400*ms)
			s.heard(lengths{1: second, 2: 800 * ms})
		},
		"questions and answers release": func(s *scene) {
			s.v.present(qaPhase)
			s.said("", "我覺得不用")
			s.sound(2, 400*ms)
			s.heard(lengths{2: 400 * ms})
		},
		"free releases": func(s *scene) {
			s.v.set(SpeakFree, s.now)
			s.said("", "我覺得不用")
			s.sound(2, 400*ms)
			s.heard(lengths{2: 400 * ms})
		},
	} {
		t.Run(name, func(t *testing.T) { play(newScene(t, SpeakCalled)) })
	}
}
