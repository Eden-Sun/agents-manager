package meeting

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

var meetingPeople = []string{"王小明", "陳大華", "Alice Wong"}

func (s *scene) said(who, text string) { s.v.user(text, who, meetingPeople, s.now) }

func (s *scene) reply(mark byte, d time.Duration) {
	s.quiet(900 * time.Millisecond)
	s.sound(mark, d)
	s.quiet(2 * second)
}

func TestWhatInvitesAFollowUp(t *testing.T) {
	for _, text := range []string{
		"那明天呢？", "那明天呢", "為什麼", "为什么", "再說一次", "再说一次", "請說明", "请说明",
		"幫我整理一下", "帮我整理一下", "可以再說一次嗎", "這樣好不好", "有沒有其他方法", "有没有其他方法",
		"什麼時候上線", "怎麼做", "誰負責", "哪一個比較好", "多少錢", "幾點開始", "然後呢", "所以呢",
		"那麼，請問進度", "對了，下一步是什麼", "好，繼續", "這個部分，再說一次", "明天，你可以嗎", "你覺得呢",
		"could you repeat that", "Can you explain it", "what about tomorrow", "why", "And then?",
		"OK, tell me more", "please summarize", "how does that work", "is that right", "say that again",
	} {
		t.Run(text, func(t *testing.T) {
			s := newScene(t, SpeakCalled)
			called(s)
			s.said("", text)
			s.reply(2, second)
			s.heard(lengths{1: second, 2: second})
		})
	}
}

func TestWhatDoesNotInviteAFollowUp(t *testing.T) {
	for _, text := range []string{
		"我覺得這樣不錯", "我们下周再看", "報告已經寄出去了", "沒什麼問題", "没什么问题", "什麼都可以", "我幾乎做完了",
		"這幾天很忙", "我不知道為什麼會這樣", "我明天請假", "到時候再說", "差不多了", "不不不", "嗯", "好的，謝謝",
		"I think that works", "we shipped it yesterday", "that is fine", "what a great idea",
		"小明，你明天可以嗎", "阿華你覺得呢", "老王，幫我看一下", "王小明，可以嗎", "小明覺得呢", "大華怎麼看",
		"你覺得呢，大華", "John, can you check it?", "Alice, what do you think?", "what do you think, Alice",
		"那小明你說說看",
	} {
		t.Run(text, func(t *testing.T) {
			s := newScene(t, SpeakCalled)
			called(s)
			s.said("", text)
			s.reply(2, second)
			s.said("", "那下一個呢")
			s.reply(3, second)
			s.heard(lengths{1: second, 3: second})
		})
	}
}

func TestWhoAsksTheFollowUp(t *testing.T) {
	const ms = time.Millisecond
	call := func(s *scene, who string) {
		s.said(who, "弱雞")
		s.sound(1, second)
		s.quiet(2 * second)
	}
	for name, play := range map[string]func(*scene){
		"the caller": func(s *scene) {
			call(s, "王小明")
			s.said("王小明", "那明天呢")
			s.reply(2, second)
			s.heard(lengths{1: second, 2: second})
		},
		"another speaker, then the caller": func(s *scene) {
			call(s, "王小明")
			s.said("陳大華", "那明天呢")
			s.reply(2, second)
			s.said("王小明", "那後天呢")
			s.reply(3, second)
			s.heard(lengths{1: second, 3: second})
		},
		"unknown caller": func(s *scene) {
			call(s, "")
			s.said("陳大華", "那明天呢")
			s.reply(2, second)
			s.heard(lengths{1: second, 2: second})
		},
		"unknown asker": func(s *scene) {
			call(s, "王小明")
			s.said("", "那明天呢")
			s.reply(2, second)
			s.heard(lengths{1: second, 2: second})
		},
		"a new call changes the caller": func(s *scene) {
			call(s, "王小明")
			s.said("陳大華", "弱雞")
			s.reply(2, second)
			s.said("王小明", "那明天呢")
			s.reply(3, second)
			s.said("陳大華", "那明天呢")
			s.reply(4, second)
			s.heard(lengths{1: second, 2: second, 4: second})
		},
		"mute forgets the caller": func(s *scene) {
			call(s, "王小明")
			s.v.set(SpeakOff, s.now)
			s.v.set(SpeakCalled, s.now)
			if s.v.caller != "" {
				s.t.Error("caller kept")
			}
		},
		"another speaker cancels an unused admission and the window stays": func(s *scene) {
			call(s, "王小明")
			s.said("王小明", "那明天呢")
			s.quiet(500 * ms)
			s.said("陳大華", "我先去倒水")
			s.reply(2, second)
			s.said("王小明", "那後天呢")
			s.reply(3, second)
			s.heard(lengths{1: second, 3: second})
		},
		"another addressee cancels an unused admission": func(s *scene) {
			call(s, "")
			s.said("", "那明天呢")
			s.quiet(500 * ms)
			s.said("", "小明，你有空嗎")
			s.reply(2, second)
			s.heard(lengths{1: second})
		},
		"the asker talking on keeps it": func(s *scene) {
			call(s, "王小明")
			s.said("王小明", "那明天呢")
			s.quiet(500 * ms)
			s.said("王小明", "我是說下午")
			s.reply(2, second)
			s.heard(lengths{1: second, 2: second})
		},
		"a playing answer is never cut": func(s *scene) {
			call(s, "王小明")
			s.said("王小明", "那明天呢")
			s.sound(2, second)
			s.said("陳大華", "我覺得不用")
			s.said("陳大華", "小明，你有空嗎")
			s.sound(2, second)
			s.heard(lengths{1: second, 2: 2 * second})
		},
		"a short answer plays": func(s *scene) {
			call(s, "王小明")
			s.said("王小明", "可以嗎")
			s.reply(2, 400*ms)
			s.heard(lengths{1: second, 2: 400 * ms})
		},
		"a sound already held is not played for talk": func(s *scene) {
			call(s, "王小明")
			s.sound(2, 400*ms)
			s.said("陳大華", "我覺得不用")
			s.quiet(2 * second)
			s.said("王小明", "那明天呢")
			s.reply(3, second)
			s.heard(lengths{1: second, 3: second})
		},
	} {
		t.Run(name, func(t *testing.T) { play(newScene(t, SpeakCalled)) })
	}
}

func TestOtherPeoplesTalkAfterACallInTheService(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out := capture(t)
		defer slog.SetDefault(slog.Default())
		base := &fake{changes: make(chan PageState, 1), fakeAudio: audio(), captions: make(chan Caption), redials: make(chan bool)}
		base.call = &fakeCall{fakeAudio: audio(), captions: base.captions, redials: base.redials}
		base.count.Store(3)
		sf := &speakerFake{fake: base, speakers: make(chan SpeakerEvent, 16), call: &speakerCall{fakeCall: base.call}}
		s, err := New(t.Context(), Config{Phone: sf, Joiner: sf, Calls: &voicecall.Service{}, Dir: t.TempDir(),
			Entry: always, Eligible: always, Emit: emitNothing})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Shutdown(t.Context())
		v, err := s.Start(t.Context(), "bot", testLink, marker)
		if err != nil {
			t.Fatal(v, err)
		}
		synctest.Wait()
		s.awake()
		if _, err := s.press(true, SpeakCalled); err != nil {
			t.Fatal(err)
		}
		play := func(mark byte, n int) (heard int) {
			for range n {
				time.Sleep(20 * time.Millisecond)
				in := Frame{}
				if mark != 0 {
					in[0], in[1] = mark, 1
				}
				base.call.in <- in
				if got := <-base.out; got[1] != 0 {
					heard++
				}
				synctest.Wait()
			}
			return heard
		}
		speak := func(who, text string) {
			now := time.Now().UTC()
			sf.speakers <- SpeakerEvent{Kind: "start", Name: who, At: now}
			synctest.Wait()
			play(0, 60)
			sf.speakers <- SpeakerEvent{Kind: "stop", Name: who, At: time.Now().UTC()}
			synctest.Wait()
			base.captions <- Caption{Who: "user", Text: text, At: time.Now().UTC()}
			synctest.Wait()
		}
		answer := func(mark byte, n int) int { return play(mark, n) + play(0, 50) }
		speak("陳大華", "大家早")
		speak("王小明", "弱雞，進度如何")
		if got := answer(1, 36); got != 36 {
			t.Fatal("the called answer", got)
		}
		for i, c := range []struct {
			who, text string
			frames    int
		}{
			{"陳大華", "我覺得下週再看", 20},
			{"王小明", "大華，你那邊好了嗎", 196},
			{"陳大華", "那明天呢", 231},
			{"王小明", "我先把畫面分享出來", 480},
		} {
			speak(c.who, c.text)
			if got := answer(byte(i+2), c.frames); got != 0 {
				t.Errorf("%d frames after talk %d", got, i)
			}
		}
		if _, err := s.press(true, SpeakOff); err != nil {
			t.Fatal(err)
		}
		if _, err := s.press(true, SpeakCalled); err != nil {
			t.Fatal(err)
		}
		speak("王小明", "弱雞")
		answer(10, 50)
		speak("王小明", "那明天呢")
		if got := answer(11, 50); got != 50 {
			t.Error("a genuine follow-up", got)
		}
		speak("王小明", "可以嗎")
		if got := answer(12, 20); got != 20 {
			t.Error("a short answer", got)
		}
		sf.redials <- true
		synctest.Wait()
		sf.redials <- false
		synctest.Wait()
		s.mu.Lock()
		if s.current.voice.caller != "" {
			t.Error("caller kept over a redial")
		}
		s.mu.Unlock()
		s.Leave()
		synctest.Wait()
		for _, private := range []string{"王小明", "陳大華", "大家早", "分享"} {
			if strings.Contains(out.String(), private) {
				t.Error("private text in the log")
			}
		}
	})
}

func always(context.Context, string) bool { return true }

func emitNothing(context.Context, string, any) error { return nil }

var talkForOthers = []string{
	"阿凱有要報嗎？", "小恩來評一下可行性", "老王有空嗎？", "文哥要不要先講？", "美姐看得懂嗎", "陳經理有沒有意見？", "王老師怎麼看？",
	"阿明。", "小馬。小馬。", "大華？", "阿德？", "John?",
	"還有幾位啊？", "還有誰要報？", "還有人要補充嗎", "大家有問題嗎？", "各位覺得如何？", "你們那邊可以嗎", "我們今天還有幾位啊？",
	"只剩阿瑞嗎？", "誰要先開始？", "有人要先講嗎", "any questions from anyone?", "who wants to go first?",
	"聽得到嗎？", "有聲音嗎", "看得到嗎", "看得到畫面嗎？", "畫面有出來嗎", "听得见吗", "can you hear me?", "can you see my screen?",
	"下一頁", "上一頁，謝謝", "往下", "回到第三頁", "麻煩換頁", "next slide please", "next page", "可以下一頁嗎？",
	"新年快樂！", "大家再見", "拜拜", "bye", "happy new year!", "大家早安",
	"我在開會呢", "還早呢", "他還沒來呢", "我正在看呢", "那還早呢",
	"小美呢？我們先問阿哲",
	"老闆，可以嗎", "大華，你有要報嗎", "大華，怎麼看", "阿凱，明天呢",
}

var talkForTheBot = []string{
	"那他呢", "那現在呢", "誰負責？", "幾點開始？", "有幾個據點？", "那明天呢", "你覺得呢", "預算呢", "然後呢", "還有呢", "那第二點呢",
	"預算，怎麼算", "小數點要取幾位？", "小心一點的做法是什麼？", "老實說這樣可行嗎", "為什麼？", "再說一次", "請說明風險",
	"幫我整理重點", "這樣可以嗎？", "進度到哪裡了？", "成本是多少", "多久可以完成？", "有沒有替代方案", "what about the budget?",
	"why is that?", "could you say more", "summarize that please",
}

func TestTalkThatIsNeverForTheBot(t *testing.T) {
	if len(talkForOthers) < 40 || len(talkForTheBot) < 20 {
		t.Fatal(len(talkForOthers), len(talkForTheBot))
	}
	for _, text := range talkForOthers {
		s := newScene(t, SpeakCalled)
		called(s)
		s.said("", text)
		if !s.v.admitted.IsZero() {
			t.Errorf("admitted %q", text)
		}
		s.said("", "那下一個呢")
		if s.v.admitted.IsZero() {
			t.Errorf("window used up by %q", text)
		}
		s = newScene(t, SpeakCalled)
		called(s)
		s.said("", "那明天呢")
		s.said("", text)
		if !strings.HasSuffix(text, "呢") && text != "John?" && !s.v.admitted.IsZero() {
			t.Errorf("cancel %q", text)
		}
	}
}

func TestTalkThatIsForTheBot(t *testing.T) {
	for _, text := range talkForTheBot {
		s := newScene(t, SpeakCalled)
		called(s)
		s.said("", text)
		if s.v.admitted.IsZero() {
			t.Errorf("lost %q", text)
		}
	}
}
