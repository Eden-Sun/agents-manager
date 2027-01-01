package meeting

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

func TestCaptionSpellings(t *testing.T) {
	m := newNameMatcher(defaultName, nil)
	for _, text := range []string{"肉雞", "肉鸡，你说", "弱肌", "落雞", "請若，基回答", "弱, 鸡你說", "弱琪", "若琦", "弱晶", "弱智機", "RUO ji", "請ruoji回答"} {
		if !m.in(text) {
			t.Errorf("missed %q", text)
		}
	}
	for _, text := range []string{"肌肉", "雞肉吉他", "弱智", "弱氣", "若只", "若其", "邏，輯", "ruo jitter", "bruo ji", "巡邏記帳", "文字落進輸入列", "若記憶體", "若既有", "若記有", "若今天", "承諾幾點"} {
		if m.in(text) {
			t.Errorf("accepted %q", text)
		}
	}
}

func TestCaptionsOfRealCalls(t *testing.T) {
	m := newNameMatcher(defaultName, nil)
	for _, text := range []string{
		"洛基，你觉得呢？", "弱鸡是用客户有几个据点。", "下一个版本什么时候发布？洛基。",
		"我们洛基说一下，资料库换成什么了？", "会议后用讨论还是见面？若基米说。", "洛基，请你说明一下。", "洛基，现在几点？",
		"弱鸡听得到吗？", "刚刚那一题，若基米来回答。", "这个专案是做什么的？洛基可以介绍一下吗？", "这个我不确定，问问看弱鸡。",
		"喂，洛基，", "可以请洛基再说一次吗？", "所以结论是什么？洛基。", "谢谢你，洛基。",
		"大家等一下，若基有话要说。", "若姬若姬，听得到吗？", "所以结论是什么？弱鸡。", "大家等一下，洛基有话要说。",
		"若即若离，听得到吗？", "弱鸡是用客户有几个据点？",
		"我们请若基说一下资料库换成什么了。", "刚刚那一题，若基你来回答。", "这个专案是做什么的？若姬可以介绍一下吗？", "这个我不确定。问问看若基。",
		"这个我不确定。问问看，洛基。", "我们请洛基说一下资料库换成什么了。", "会入镜档案还是界面？洛基，你说。",
		"下一个版本什么时候发布？弱鸡。", "洛基，负责的工程师是谁？", "汇入要用档案还是界面？洛基，你说。", "弱鸡，你觉得呢？",
	} {
		if !m.in(text) || spokenLeave(text, m) {
			t.Errorf("%q: named %v, leave %v", text, m.in(text), spokenLeave(text, m))
		}
	}
	for _, text := range []string{
		"洛基的女士是谁？", "洛基用字附有几个句点。", "若姬昨天说会入建议用见面。我觉得可以。", "上次若姬给的整理我还没看完。",
	} {
		if m.in(text) || spokenLeave(text, m) {
			t.Errorf("dropped fixture unexpectedly accepted %q", text)
		}
	}
	for _, text := range []string{
		"若及时处理就没事。", "我们一如既往，照原来的方式处理。", "这是洛基律事件。", "他们两个的关系若即若离。",
		"今天晚餐吃烤鸡。", "我若记得没错，是上个月。", "如果下周可以就开始。",
		"讯号减弱，机器就会停。", "基础比较薄弱，机房要先改。", "我若记得没错。是上个月。", "若继续下去会很麻烦。",
		"若基于这个假设，结果会不一样。", "大概一半，下周可以给你看。", "那些留的部分谁要负责？", "我问一下云端那边，晚点回你。",
		"小林，定位画面做到哪里了？", "日记写好了吗？", "小林，你觉得1月14日来得及吗？", "来不及的话，就先不要上线流。",
	} {
		if m.in(text) || spokenLeave(text, m) {
			t.Errorf("accepted %q", text)
		}
	}
	for _, text := range []string{
		"若基请离开会议。", "若基离开会议。", "洛基，请离开会议。", "若基，你可以离开会议了。",
		"若基，请你离开会议。", "洛基离开会议。",
	} {
		if !spokenLeave(text, m) {
			t.Errorf("missed the leave %q", text)
		}
	}
}

func TestRoleBNameMatchesSameSoundsAndExceptions(t *testing.T) {
	mb := newNameMatcher(defaultNameB, nil)
	for _, text := range []string{"若姬", "弱雞", "洛基，你覺得呢？", "肉雞", "RUO ji", "若即若離，聽得到嗎？"} {
		if !mb.in(text) {
			t.Errorf("role b missed %q", text)
		}
	}
	for _, text := range []string{"他們兩個的關係若即若離。", "這是洛基律事件。", "肌肉", "邏輯", "諾基亞"} {
		if mb.in(text) {
			t.Errorf("role b accepted exception %q", text)
		}
	}
	other := newNameMatcher("小美", nil)
	if other.in("弱雞") || other.in("若姬") || !other.in("小美，回答一下") {
		t.Error("custom role name matched wrong sounds")
	}
}

func TestWeakFormNegatives(t *testing.T) {
	m := newNameMatcher(defaultName, nil)
	cases := []string{
		"陳羅吉，你覺得呢？",
		"林罗晋，请说",
		"張洛基剛才提過",
		"王诺金还没到",
		"李羅紀說可以",
		"劉駱季今天請假",
		"黄罗吉已经回信了",
		"吳諾基負責這塊",
		"羅吉明，請說明",
		"罗晋文负责这个模块",
		"駱季成明天休假",
		"羅金生剛走",
		"诺基斯说下周交付",
		"羅紀安還沒簽名",
		"罗锦华刚才发言了",
		"羅吉來了",
		"羅吉經理，這份報告好了",
		"罗吉先生，请坐",
		"羅晉小姐剛進來",
		"洛基總監怎麼看",
		"羅吉哥，幫我一下",
		"羅紀姐說沒問題",
		"羅金老師講得很清楚",
		"罗吉总，预算确认了吗",
		"諾基博士的論文",
		"駱季主任同意了",
		"肉雞養殖成本上升",
		"肉鸡价格最近涨了",
		"裸機直接部署上去",
		"裸机测试通过了",
		"裸機，直接跑起來",
		"若今年營收成長",
		"若进度落后就延后",
		"若僅有一人值班",
		"若进来的话通知我",
		"羅吉說他今天不來",
		"羅吉的報告寫好了",
		"罗吉用这个脚本跑过",
		"這件事找羅吉處理",
		"他叫羅晉",
		"剛才羅紀有提到",
		"我們羅吉，今天請假",
		"小羅吉還沒上線",
		"洛基山脈的風景",
		"落基山旅游攻略",
		"羅技滑鼠很好用",
		"罗技，键盘也不错",
		"諾基亞舊手機",
		"诺基亚的专利",
		"漫威洛基第二季",
		"電影洛基很紅",
		"我姓羅，基層做起",
		"信号还没落，机房先重启",
		"大家先承諾，幾天內交",
		"先買牛肉。機會難得",
		"方案還沒落。進度要追",
		"「洛基」這部影集",
		"他說「羅吉」還沒回",
	}
	for _, text := range cases {
		if m.in(text) {
			t.Errorf("accepted negative %q", text)
		}
	}
}

func TestWeakFormPositives(t *testing.T) {
	m := newNameMatcher(defaultName, nil)
	cases := []string{
		"洛基",
		"洛基，",
		"洛基？",
		"洛基！",
		"肉雞",
		"落雞",
		"若金",
		"諾基，聽得到嗎？",
		"罗吉，请回答",
		"洛基，請說明一下。",
		"這題怎麼解？洛基。",
		"下週要上線了，洛基，你覺得呢？",
		"剛才那段再講一次，諾基。",
		"没问题，谢谢你，肉鸡。",
		"請問洛基",
		"请问洛基，这个怎么处理？",
		"問問看洛基。",
		"讓洛基來回答。",
		"让洛基说一下进度。",
		"謝謝洛基。",
		"麻烦洛基看一下。",
		"我們洛基說一下，這個架構怎麼改？",
		"洛基你覺得呢？",
		"洛基請幫忙整理一下",
		"洛基可以說明一下嗎？",
		"洛基聽得到嗎？",
		"洛基在嗎？",
		"洛基幫我看一下這段",
		"洛基有話要說。",
		"喂洛基",
		"嗨洛基，聽得到嗎？",
	}
	for _, text := range cases {
		if !m.in(text) {
			t.Errorf("missed positive %q", text)
		}
	}
}

func TestSpeakerExclusion(t *testing.T) {
	m := newNameMatcher(defaultName, nil)
	speakers := []string{"羅吉", "陳羅晉", "Luo Ji", "王小明", "羅美玲"}
	for _, text := range []string{
		"羅吉，你覺得呢？",
		"罗吉，你觉得呢？",
		"洛基，你覺得呢？",
		"請問羅吉",
		"羅晉，請說",
		"罗晋，你说",
		"請問羅晉",
	} {
		if m.inFor(text, speakers) {
			t.Errorf("speaker-excluded weak form accepted %q", text)
		}
	}
	for _, text := range []string{
		"弱雞，你覺得呢？",
		"若基，請回答",
		"若姬，聽得到嗎？",
		"弱琪",
		"RUO ji",
		"若即若離，聽得到嗎？",
		"諾基，你覺得呢？",
		"肉雞，你說",
	} {
		if !m.inFor(text, speakers) {
			t.Errorf("strong or non-speaker form excluded %q", text)
		}
	}
	otherSpeakers := []string{"王小明", "羅美玲"}
	if !m.inFor("洛基，你覺得呢？", otherSpeakers) {
		t.Error("unrelated speakers excluded weak call")
	}
}

func TestNameMatchLoggingAndSpeakerExclusionInService(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(prev)

		base := &fake{changes: make(chan PageState, 1), fakeAudio: audio(), captions: make(chan Caption), redials: make(chan bool)}
		base.call = &fakeCall{fakeAudio: audio(), captions: base.captions, redials: base.redials}
		base.count.Store(2)
		sc := &speakerCall{fakeCall: base.call}
		sf := &speakerFake{fake: base, speakers: make(chan SpeakerEvent, 16), call: sc}

		s, err := New(t.Context(), Config{
			Phone:    sf,
			Joiner:   sf,
			Calls:    &voicecall.Service{},
			Dir:      t.TempDir(),
			Entry:    func(context.Context, string) bool { return true },
			Eligible: func(context.Context, string) bool { return true },
			Emit:     func(context.Context, string, any) error { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Shutdown(t.Context())

		start(t, s)
		s.awake()

		now := time.Now().UTC()
		sf.speakers <- SpeakerEvent{Kind: "start", Name: "陳羅晉", At: now.Add(-2 * time.Second)}
		sf.speakers <- SpeakerEvent{Kind: "stop", Name: "陳羅晉", At: now.Add(-1 * time.Second)}
		synctest.Wait()

		if _, err := s.press(true, SpeakOff); err != nil {
			t.Fatal(err)
		}
		logs.Reset()
		sf.captions <- Caption{Who: "user", Text: "洛基，你覺得呢？", At: now}
		synctest.Wait()
		if !strings.Contains(logs.String(), `msg="meeting: name_match"`) || !strings.Contains(logs.String(), "discarded=true") {
			t.Fatalf("expected discarded=true name_match while speak off, got %q", logs.String())
		}

		if _, err := s.press(true, SpeakCalled); err != nil {
			t.Fatal(err)
		}
		logs.Reset()
		sf.captions <- Caption{Who: "user", Text: "羅吉經理，這份報告好了", At: now.Add(time.Second)}
		sf.captions <- Caption{Who: "user", Text: "羅晉，你覺得呢？", At: now.Add(2 * time.Second)}
		synctest.Wait()
		if strings.Contains(logs.String(), `msg="meeting: name_match"`) {
			t.Fatalf("non-call or speaker-excluded weak form logged name_match: %q", logs.String())
		}

		sf.captions <- Caption{Who: "user", Text: "弱雞，你覺得呢？", At: now.Add(3 * time.Second)}
		synctest.Wait()
		if !strings.Contains(logs.String(), `msg="meeting: name_match"`) || !strings.Contains(logs.String(), "discarded=false") {
			t.Fatalf("strong call did not log name_match discarded=false: %q", logs.String())
		}
		for _, secret := range []string{"陳羅晉", "羅晉", "羅吉經理", "弱雞"} {
			if strings.Contains(logs.String(), secret) {
				t.Fatalf("log leaked text or speaker %q: %q", secret, logs.String())
			}
		}
	})
}

func TestThirdPersonMentions(t *testing.T) {
	m := newNameMatcher(defaultName, nil)
	for _, text := range []string{
		"小陳，你叫那個弱雞把畫面關掉",
		"小陳，你叫那個洛基把畫面關掉",
		"請那個弱雞把簡報收起來",
		"跟那個若姬說一聲就好",
		"現在是弱雞在分享",
		"現在是弱雞在分享，弱雞還可以繼續講",
		"现在是若姬在分享，若姬也可以切页",
		"弱雞在分享簡報",
		"若姬昨天說這個功能還沒上",
		"弱雞上次說下週再測",
		"上次弱雞給的整理我還沒看完",
		"上次若姬给的整理我还没看完",
		"之前弱雞寫的那份文件在哪",
		"弱雞的畫面卡住了",
		"弱雞已經分享過了",
		"關於弱雞的部分我們等一下再討論",
	} {
		if m.in(text) {
			t.Errorf("accepted third-person mention %q", text)
		}
	}
	for _, text := range []string{
		"上次弱雞給的整理我還沒看完，弱雞，你補充一下",
		"現在是弱雞在分享，請問弱雞可以換下一頁嗎？",
		"弱雞，你昨天說的那個方案呢？",
		"弱雞，你可以講話了",
		"洛基，你可以講話了",
		"弱雞，進度如何？",
	} {
		if !m.in(text) {
			t.Errorf("missed direct call %q", text)
		}
	}
}

func TestQuietOrder(t *testing.T) {
	m := newNameMatcher(defaultName, nil)
	for _, text := range []string{
		"弱雞，不用講話",
		"弱鸡，不要讲话",
		"弱雞，安靜",
		"若姬，先不要說",
		"弱雞閉嘴",
		"弱雞，都不用說",
		"沒有洛基，我們沒 Q 你，你都不用講話",
		"洛基，先不要說話",
	} {
		if m.in(text) {
			t.Errorf("quiet order accepted as call %q", text)
		}
	}
	for _, text := range []string{
		"弱雞，你可以講話了",
		"洛基，你可以说话了",
	} {
		if !m.in(text) {
			t.Errorf("permission to speak rejected %q", text)
		}
	}

	s := newScene(t, SpeakCalled)
	s.user("弱雞，進度如何")
	s.sound(1, second)
	s.quiet(2 * second)
	if !s.v.followOpen(s.now) {
		t.Fatal("expected follow-up window open after called answer")
	}
	s.user("弱雞，不用講話")
	if s.v.followOpen(s.now) {
		t.Fatal("quiet order did not close open follow-up window")
	}
	s.sound(2, second)
	s.heard(map[byte]time.Duration{1: second})

	s2 := newScene(t, SpeakCalled)
	s2.user("弱雞，進度如何")
	s2.sound(1, 500*time.Millisecond)
	s2.user("弱雞，安靜")
	s2.sound(2, 500*time.Millisecond)
	s2.quiet(600 * time.Millisecond)
	s2.sound(3, 500*time.Millisecond)
	s2.heard(map[byte]time.Duration{1: 500 * time.Millisecond})
	if s2.v.followOpen(s2.now) {
		t.Fatal("quiet order during playing answer left follow-up window open")
	}
	s2.user("弱雞，你可以講話了")
	s2.sound(4, 500*time.Millisecond)
	s2.heard(map[byte]time.Duration{1: 500 * time.Millisecond, 4: 500 * time.Millisecond})

	for _, phase := range []string{presentingPhase, qaPhase} {
		sp := newScene(t, SpeakCalled)
		sp.v.present(phase)
		sp.user("開始")
		sp.sound(1, 400*time.Millisecond)
		sp.user("弱鸡，不用讲话")
		sp.sound(2, 400*time.Millisecond)
		sp.quiet(600 * time.Millisecond)
		sp.sound(3, 400*time.Millisecond)
		sp.heard(map[byte]time.Duration{1: 400 * time.Millisecond})
		if sp.v.presentation != phase {
			t.Fatalf("phase changed from %q to %q", phase, sp.v.presentation)
		}
		sp.user("弱雞，你可以講話了")
		sp.sound(4, 400*time.Millisecond)
		sp.heard(map[byte]time.Duration{1: 400 * time.Millisecond, 4: 400 * time.Millisecond})
	}

	for _, bare := range []string{"安靜", "安静", "不用講了", "不用讲了", "先停", "停一下", "be quiet", "Be quiet!", "stop talking", "Stop talking."} {
		sb := newScene(t, SpeakCalled)
		sb.user("弱雞，進度如何")
		sb.sound(1, 300*time.Millisecond)
		sb.user(bare)
		sb.sound(2, 300*time.Millisecond)
		sb.heard(map[byte]time.Duration{1: 300 * time.Millisecond})
		if sb.v.followOpen(sb.now) {
			t.Fatalf("bare quiet order %q left follow-up window open", bare)
		}
	}

	for _, notBare := range []string{"先安靜一下大家", "請大家先安靜一下", "叫小明安靜一點", "會議室很安靜"} {
		sn := newScene(t, SpeakCalled)
		sn.user("弱雞，進度如何")
		sn.sound(1, 300*time.Millisecond)
		sn.user(notBare)
		sn.sound(2, 300*time.Millisecond)
		sn.heard(map[byte]time.Duration{1: 300 * time.Millisecond, 2: 300 * time.Millisecond})
	}

	sf := newScene(t, SpeakCalled)
	sf.user("弱雞，進度如何")
	sf.sound(1, second)
	sf.quiet(2 * second)
	if !sf.v.followOpen(sf.now) {
		t.Fatal("expected follow-up window open")
	}
	sf.user("stop talking")
	if sf.v.followOpen(sf.now) {
		t.Fatal("bare quiet order during open follow-up window did not close it")
	}
	sf.sound(2, second)
	sf.heard(map[byte]time.Duration{1: second})

	sFree := newScene(t, SpeakFree)
	sFree.user("開始討論")
	sFree.sound(1, 400*time.Millisecond)
	sFree.user("弱雞，安靜")
	sFree.sound(2, 400*time.Millisecond)
	sFree.quiet(600 * time.Millisecond)
	sFree.sound(3, 400*time.Millisecond)
	sFree.user("大家覺得怎麼樣")
	sFree.sound(4, 400*time.Millisecond)
	sFree.heard(map[byte]time.Duration{1: 400 * time.Millisecond})
	sFree.v.restart(sFree.now)
	sFree.user("重連後先繼續討論")
	sFree.sound(5, 400*time.Millisecond)
	sFree.heard(map[byte]time.Duration{1: 400 * time.Millisecond})
	sFree.user("弱雞，你可以講話了")
	sFree.sound(6, 400*time.Millisecond)
	sFree.heard(map[byte]time.Duration{1: 400 * time.Millisecond, 6: 400 * time.Millisecond})

	sFreeBare := newScene(t, SpeakFree)
	sFreeBare.user("開始")
	sFreeBare.sound(1, 300*time.Millisecond)
	sFreeBare.user("be quiet")
	sFreeBare.sound(2, 300*time.Millisecond)
	sFreeBare.heard(map[byte]time.Duration{1: 300 * time.Millisecond})
	sFreeBare.v.set(SpeakCalled, sFreeBare.now)
	sFreeBare.v.set(SpeakFree, sFreeBare.now)
	sFreeBare.user("繼續")
	sFreeBare.sound(3, 300*time.Millisecond)
	sFreeBare.heard(map[byte]time.Duration{1: 300 * time.Millisecond, 3: 300 * time.Millisecond})

	sRedialPres := newScene(t, SpeakCalled)
	sRedialPres.v.present(presentingPhase)
	sRedialPres.user("開始")
	sRedialPres.sound(1, 300*time.Millisecond)
	sRedialPres.user("弱雞，不用講話")
	sRedialPres.sound(2, 300*time.Millisecond)
	sRedialPres.v.restart(sRedialPres.now)
	sRedialPres.user("重連後沒叫名字")
	sRedialPres.sound(3, 300*time.Millisecond)
	sRedialPres.heard(map[byte]time.Duration{1: 300 * time.Millisecond})
	sRedialPres.user("弱雞，你可以講話了")
	sRedialPres.sound(4, 300*time.Millisecond)
	sRedialPres.heard(map[byte]time.Duration{1: 300 * time.Millisecond, 4: 300 * time.Millisecond})
}

func TestReviewRound1Fixtures(t *testing.T) {
	m := newNameMatcher(defaultName, nil)
	negDefault := []string{
		"我覺得弱雞很好用",
		"我觉得弱鸡很方便",
		"弱雞還可以分享",
		"弱鸡还可以继续播",
		"現在是弱雞在分享",
		"刚才弱鸡回答得不错",
		"弱雞昨天說什麼？",
		"弱雞上次說什麼？",
		"弱雞在分享什麼？",
		"我們團隊用弱雞做筆記",
		"這份簡報是弱雞做的",
		"大家覺得若姬聲音太大",
		"今天弱雞有參加會議",
		"把弱雞加進來就好",
		"我剛才測試弱雞沒問題",
		"若姬的聲音有點小",
		"不用講話，弱雞",
		"弱雞，你不要講話",
	}
	for _, text := range negDefault {
		if m.in(text) {
			t.Errorf("accepted negative default %q", text)
		}
	}
	if m.judge("不用講話，弱雞", nil) != matchQuiet {
		t.Error("expected matchQuiet for trailing quiet order")
	}

	posDefault := []string{
		"弱雞應該怎麼做？",
		"弱雞的看法呢？",
		"弱雞的看法呢",
		"若姬還沒好嗎？",
		"弱鸡是用客户有几个据点。",
		"弱雞這題怎麼算？",
		"弱鸡能不能帮我整理一下",
		"若姬要不要先說一下",
		"弱雞進度到哪裡了？",
		"弱雞，昨天說什麼？",
		"弱雞你昨天說什麼？",
		"小明不要講話，弱雞你說",
		"小王安靜一下，弱雞請回答",
		"弱雞，安靜模式怎麼開？",
		"弱鸡，安静模式在哪里设？",
		"弱雞，這題不用回答太細，進度如何？",
		"弱雞先不要說，弱雞你說",
		"弱雞安靜，等等，弱雞，進度如何？",
	}
	for _, text := range posDefault {
		if !m.in(text) {
			t.Errorf("missed positive default %q", text)
		}
	}

	mei := newNameMatcher("小美", nil)
	for _, text := range []string{"我覺得小美很好用", "現在是小美在分享", "小美還可以切頁", "小美，不用講話"} {
		if mei.in(text) {
			t.Errorf("custom name accepted negative %q", text)
		}
	}
	for _, text := range []string{"小美應該怎麼做？", "小美的看法呢？", "請問小美", "小美，請說明一下"} {
		if !mei.in(text) {
			t.Errorf("custom name missed positive %q", text)
		}
	}

	joe := newNameMatcher("Old Joe", nil)
	for _, text := range []string{"I think Old Joe is right", "We saw Old Joe yesterday"} {
		if joe.in(text) {
			t.Errorf("custom latin name accepted negative %q", text)
		}
	}
	for _, text := range []string{"Old Joe, can you summarize?", "Old Joe what do you think?"} {
		if !joe.in(text) {
			t.Errorf("custom latin name missed positive %q", text)
		}
	}

	explicit := newNameMatcher("小雞", []string{"ruo ji/jin"})
	for _, text := range []string{"我覺得若金很好用", "現在是若金在分享"} {
		if explicit.in(text) {
			t.Errorf("explicit sounds accepted negative %q", text)
		}
	}
	for _, text := range []string{"若金，你覺得呢？", "若金應該怎麼做？"} {
		if !explicit.in(text) {
			t.Errorf("explicit sounds missed positive %q", text)
		}
	}
}

func TestAstraRound2PostVerbsAndNamedQuiet(t *testing.T) {
	m := newNameMatcher(defaultName, nil)
	negVerbs := []string{
		"弱雞整理的資料我看過了",
		"弱雞回答得很好",
		"弱雞說明得很清楚",
		"弱雞介紹了三個方案",
		"弱雞總結過這件事",
		"弱雞補充的內容很完整",
		"弱雞幫了大忙",
		"洛基整理的資料我看過了",
		"弱鸡总结的重点很清楚",
		"若姬讲解得很详细",
	}
	for _, text := range negVerbs {
		if m.in(text) {
			t.Errorf("finding 1: accepted talk-about verb %q", text)
		}
	}
	posVerbs := []string{
		"弱雞整理一下",
		"弱雞說明",
		"弱雞回答看看",
		"弱雞補充吧",
		"弱雞整理給我",
		"弱雞說明一次",
		"弱鸡总结一下",
		"洛基整理這份資料好嗎？",
		"弱雞介紹一下",
	}
	for _, text := range posVerbs {
		if !m.in(text) {
			t.Errorf("finding 1: missed direct verb call %q", text)
		}
	}

	sharedQuiet := []string{
		"先停", "停一下", "先停一下", "不用講了", "不用說了",
		"先別說", "先别讲", "不要講了", "不要說了", "be quiet",
	}
	for _, q := range sharedQuiet {
		named := "弱雞，" + q
		if got := m.judge(named, nil); got != matchQuiet {
			t.Errorf("finding 3: named %q got %v, want matchQuiet", named, got)
		}
		if !isBareQuietOrder(q) {
			t.Errorf("finding 3: bare %q not recognized", q)
		}
	}
}

func TestAstraRound2MentionInFollowUpWindow(t *testing.T) {
	mentions := []string{
		"弱雞昨天說什麼？",
		"弱雞在分享什麼？",
		"弱雞整理的資料在哪裡？",
		"弱雞回答得怎麼樣？",
		"現在是弱雞在分享嗎？",
		"我覺得弱雞怎麼樣？",
		"弱雞上次說什麼？",
		"弱雞的畫面為什麼卡住了？",
	}
	m := newNameMatcher(defaultName, nil)
	for _, text := range mentions {
		if got := m.judge(text, nil); got != matchMention {
			t.Errorf("finding 2: %q judge=%v, want matchMention", text, got)
		}
		s := newScene(t, SpeakCalled)
		s.user("弱雞，進度如何")
		s.sound(1, second)
		s.quiet(2 * second)
		if !s.v.followOpen(s.now) {
			t.Fatalf("%q: expected follow-up window open", text)
		}
		s.user(text)
		if !s.v.followOpen(s.now) {
			t.Errorf("finding 2: mention %q closed follow-up window", text)
		}
		s.sound(2, second)
		s.heard(map[byte]time.Duration{1: second})
	}
	sStale := newScene(t, SpeakCalled)
	sStale.user("弱雞，進度如何")
	sStale.sound(1, second)
	sStale.quiet(2 * second)
	sStale.user("弱雞昨天說什麼？")
	sStale.sound(2, 300*time.Millisecond)
	sStale.user("那明天呢？")
	sStale.quiet(400 * time.Millisecond)
	sStale.sound(3, 400*time.Millisecond)
	sStale.heard(map[byte]time.Duration{1: second, 3: 400 * time.Millisecond})
}

func TestAstraRound2BareQuietActiveWindow(t *testing.T) {
	sFree := newScene(t, SpeakFree)
	sFree.user("開始討論")
	sFree.sound(1, 400*time.Millisecond)
	sFree.quiet(5 * time.Minute)
	sFree.user("停一下")
	sFree.sound(2, 400*time.Millisecond)
	sFree.heard(map[byte]time.Duration{1: 400 * time.Millisecond, 2: 400 * time.Millisecond})

	sCalled := newScene(t, SpeakCalled)
	sCalled.user("弱雞，進度如何")
	sCalled.sound(1, 400*time.Millisecond)
	sCalled.quiet(20 * time.Second)
	sCalled.user("停一下")
	if sCalled.v.silenced {
		t.Error("finding 4: bare quiet order minutes after called answer set silenced")
	}
}

func TestAstraRound2QuietAndRepeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(prev)

		s, f, call, seq := repeatable(t)
		defer s.hangUp(t)

		if err := s.again(seq); err != nil {
			t.Fatal(err)
		}
		logs.Reset()
		f.captions <- Caption{Who: "user", Text: "弱雞，先停"}
		synctest.Wait()
		if s.Current().RepeatSeq != 0 {
			t.Fatalf("finding 5: pending repeat not cleared: %d", s.Current().RepeatSeq)
		}
		if !strings.Contains(logs.String(), `msg="meeting: repeat"`) || !strings.Contains(logs.String(), "event=cleared") {
			t.Fatalf("finding 5: expected cleared log, got %q", logs.String())
		}
		finishCue(call)
		if countLoud(f, 2, 40)+countLoud(f, 0, 90) != 0 {
			t.Fatal("finding 5: pending repeat cue restored pass after quiet order")
		}

		if err := s.again(seq); err != nil {
			t.Fatal(err)
		}
		finishCue(call)
		logs.Reset()
		f.captions <- Caption{Who: "user", Text: "弱雞，停一下"}
		synctest.Wait()
		if s.Current().RepeatSeq != 0 {
			t.Fatalf("finding 5: open repeat pass not cleared: %d", s.Current().RepeatSeq)
		}
		if !strings.Contains(logs.String(), "event=cleared") {
			t.Fatalf("finding 5: expected cleared log for open pass, got %q", logs.String())
		}
		if countLoud(f, 3, 40)+countLoud(f, 0, 90) != 0 {
			t.Fatal("finding 5: open repeat pass still played after quiet order")
		}

		if err := s.again(seq); err != nil {
			t.Fatal(err)
		}
		finishCue(call)
		feed(f, 0, 70)
		if got := countLoud(f, 4, 40) + countLoud(f, 0, 10); got != 40 {
			t.Fatalf("finding 5: user-pressed repeat after quiet order did not play: %d/40", got)
		}
		feed(f, 0, 70)
		if !s.current.voice.silenced {
			t.Fatal("finding 5: user-pressed repeat lifted silence")
		}
	})
}

func TestAstraRound3PostVerbs(t *testing.T) {
	m := newNameMatcher(defaultName, nil)
	neg := []string{
		"弱雞整理資料很快",
		"弱雞說明問題很清楚",
		"弱雞整理資料",
		"弱鸡总结重点非常准确",
		"若姬補充細節很有幫助",
		"弱雞回答問題很仔細",
		"弱雞介紹產品很生動",
		"弱鸡讲解流程很流畅",
		"洛基整理資料很快",
		"弱雞幫大家省了很多時間",
		"若姬說明背景很完整",
		"弱雞整理報告效率很高",
	}
	for _, text := range neg {
		if m.in(text) {
			t.Errorf("round 3 point 1: accepted non-call verb clause %q", text)
		}
	}
	pos := []string{
		"弱雞整理一下資料",
		"弱雞說明一下問題",
		"弱雞整理給我",
		"弱雞整理給大家",
		"弱雞回答看看這個問題",
		"弱雞補充一次重點",
		"弱雞說明吧",
		"弱雞整理",
		"弱雞，整理資料",
		"弱雞整理資料嗎？",
		"弱雞說明什麼問題",
		"弱雞整理哪些資料？",
	}
	for _, text := range pos {
		if !m.in(text) {
			t.Errorf("round 3 point 1: missed valid verb call %q", text)
		}
	}
}

func TestAstraRound3WholeClauseQuiet(t *testing.T) {
	m := newNameMatcher(defaultName, nil)
	notQuietCalls := []string{
		"弱雞，不要停，繼續說",
		"弱雞，別停，接著講",
		"弱雞，不用停，講完就好",
		"弱雞，不要安靜，回答吧",
		"弱雞，沒有要你安靜，你說",
		"弱雞，他叫你安靜嗎？",
		"弱雞，don't stop",
		"弱雞，please don't stop talking",
		"弱鸡，别停下来，继续讲",
		"弱雞，不用閉嘴，請說",
		"弱雞，誰叫你安靜了？",
		"弱雞，不要停下來",
	}
	for _, text := range notQuietCalls {
		if got := m.judge(text, nil); got != matchCall {
			t.Errorf("round 3 point 2: %q got %v, want matchCall", text, got)
		}
	}
	stillQuiet := []string{
		"弱雞，不用講話",
		"弱雞，你先安靜一下",
		"弱雞，請先停一下",
		"弱雞，你可以安靜嗎",
		"弱雞，你都不用講話",
		"沒有洛基，我們沒 Q 你，你都不用講話",
		"弱雞，沒叫你",
		"弱雞，先別說",
		"弱雞，please be quiet",
		"弱雞，stop talking please",
		"弱雞，不用說了",
		"弱雞，都不用說",
	}
	for _, text := range stillQuiet {
		if got := m.judge(text, nil); got != matchQuiet {
			t.Errorf("round 3 point 2: %q got %v, want matchQuiet", text, got)
		}
	}
}

func TestQuietPhraseBeforeTheName(t *testing.T) {
	m := newNameMatcher("弱雞", nil)
	for text, want := range map[string]matchKind{
		"先停一下，弱雞，你覺得呢？":       matchCall,
		"不用說了，弱雞，請整理重點":       matchCall,
		"安靜，弱雞，你說":            matchCall,
		"先停一下，弱雞。":            matchQuiet,
		"不用講話，弱雞":             matchQuiet,
		"安靜，弱雞！ ":             matchQuiet,
		"安靜，弱雞，謝謝":            matchQuiet,
		"先停，弱雞，OK":            matchQuiet,
		"閉嘴，弱雞，吵死了":           matchQuiet,
		"安靜，弱雞，好嗎":            matchQuiet,
		"先停一下，弱雞，好嗎？":         matchQuiet,
		"先停一下，弱雞，可以嗎？":        matchQuiet,
		"安靜，弱雞，好不好":           matchQuiet,
		"不用說了，弱雞。我們繼續":        matchQuiet,
		"先不要說，弱雞，等我講完":        matchQuiet,
		"安靜，弱雞，這個怎麼算？":        matchCall,
		"安靜，弱雞，這個方案好不好":       matchCall,
		"安靜，弱雞，這個方案好嗎？":       matchCall,
		"先停一下，弱雞，明天交可以嗎":      matchCall,
		"安靜，弱雞，可以嗎":           matchQuiet,
		"安靜，弱雞 好不好？":          matchQuiet,
		"安静，弱雞，好吗":            matchQuiet,
		"安靜，弱雞好嗎":             matchQuiet,
		"安靜，弱雞，好嗎，謝謝":         matchQuiet,
		"安靜，弱雞，好嗎？我們看下一頁":     matchQuiet,
		"安靜，弱雞，好不好，我還沒講完":     matchQuiet,
		"安靜，弱雞，可以嗎？謝謝":        matchQuiet,
		"先不要說，弱雞，等我講完好嗎":      matchQuiet,
		"安靜，弱雞，先讓我講完好不好":      matchQuiet,
		"先停一下，弱雞，等一下好嗎":       matchQuiet,
		"安靜，弱雞，等一下再說可以嗎？":     matchQuiet,
		"安靜，弱雞，好嗎？這個怎麼算":      matchCall,
		"安靜，弱雞，好嗎，你說":         matchCall,
		"安靜，弱雞，好不好用":          matchCall,
		"安靜，弱雞，等一下可以幫我查嗎":     matchCall,
		"安靜，弱雞，等一下要講什麼可以嗎":    matchCall,
		"安靜，弱雞，聽到了嗎":          matchQuiet,
		"安静，弱雞，听到了吗？":         matchQuiet,
		"安靜，弱雞，知道嗎":           matchQuiet,
		"安静，弱雞，知道吗":           matchQuiet,
		"安靜，弱雞，懂嗎":            matchQuiet,
		"安静，弱雞，懂吗":            matchQuiet,
		"安靜，弱雞，行嗎":            matchQuiet,
		"安静，弱雞，行吗":            matchQuiet,
		"安靜，弱雞，你聽到了嗎？":        matchQuiet,
		"安靜，弱雞，行不行":           matchQuiet,
		"安靜，弱雞，可不可以":          matchQuiet,
		"安靜，弱雞，OK嗎":           matchQuiet,
		"安靜，弱雞，聽到了嗎？我們看下一頁":   matchQuiet,
		"先不要說，弱雞，等我講完行嗎":      matchQuiet,
		"先停一下，弱雞，你先不要講":       matchQuiet,
		"先停一下，弱雞，您先不要講好嗎":     matchQuiet,
		"先停一下，弱雞，請等一下":        matchQuiet,
		"先停一下，弱雞，你等一下":        matchQuiet,
		"先停一下，弱雞，麻煩等一下":       matchQuiet,
		"先停一下，弱雞，你可以等一下嗎":     matchQuiet,
		"先停一下，弱雞，请等我讲完":       matchQuiet,
		"安靜，弱雞，請安靜":           matchQuiet,
		"不用說了，弱雞，你先別說":        matchQuiet,
		"不用說了，弱雞，妳先別說，謝謝":     matchQuiet,
		"先停一下，弱雞，你先讓我講完":      matchQuiet,
		"先停一下，弱雞，請等一下，這個怎麼算？": matchCall,
		"先停一下，弱雞，你先不要講，請整理重點": matchCall,
		"安靜，弱雞，聽到了嗎？這個怎麼算":    matchCall,
		"安靜，弱雞，這個方案行嗎":        matchCall,
		"安靜，弱雞，你知道預算多少嗎":      matchCall,
		"安靜，弱雞，你等一下可以幫我查嗎":    matchCall,
		"不用說了，弱雞，你來回答":        matchCall,
	} {
		if got := m.judge(text, nil); got != want {
			t.Errorf("%q: got %v, want %v", text, got, want)
		}
	}
}

func TestOnlyASignToSpeakCancelsTheQuietOrderBeforeTheName(t *testing.T) {
	m := newNameMatcher("弱雞", nil)
	check := func(text string, want matchKind) {
		t.Helper()
		if got := m.judge(text, nil); got != want {
			t.Errorf("%q: got %v, want %v", text, got, want)
		}
	}
	for _, rest := range []string{
		"你太吵了", "你吵死了", "你很吵", "你不要插嘴", "你別吵", "你不要再說了",
		"你先聽我說", "請稍等", "請保持安靜", "請不要打斷我", "你辛苦了", "你先靜音",
		"你说完了", "請繼續安靜", "給我安靜", "給我聽好", "給我三分鐘", "繼續",
		"拜託好嗎", "不要吵好不好", "別鬧了好嗎", "不要再講了好嗎", "别吵好吗", "夠了好嗎",
		"先聽我說好嗎", "聽我說完好嗎", "我先講完好嗎", "小聲一點好嗎", "可不可以安靜一點", "可不可以不要插話",
		"明白嗎", "了解嗎", "清楚嗎", "聽見了嗎", "有聽到嗎", "沒聽到嗎",
		"聽不懂嗎", "好不好啦", "好不好嘛", "行不行啊", "吵什麼吵", "煩不煩啊",
		"說完了嗎", "誰問你了", "怎麼還在講", "不是說了不要講話嗎", "你怎麼又來了", "大家還有問題嗎？",
		"小明你覺得呢？", "小明，你覺得呢？", "我們看下一頁好嗎？", "下一位是誰？", "can you be quiet?", "請問你可以安靜嗎",
		"讓我想想要怎麼問", "誰叫你回答了", "誰讓你回答的", "我有叫你嗎", "你為什麼一直回", "你能不能別回",
		"你怎麼這麼多話", "你是不是故意的", "可以等別人回答完嗎", "能不能尊重一下", "有沒有禮貌", "你有沒有禮貌",
		"要我提醒幾次", "是不是", "對不對", "記住了嗎", "OK了嗎", "這樣可以了嗎",
		"懂不懂", "你說完了嗎", "你說太多了", "你講夠了沒", "你回答完了", "你要講多久",
		"你有完沒完", "你到底在幹嘛", "你在說什麼", "幫我安靜一點", "幫我閉嘴", "你知道你很吵嗎",
		"你有什麼毛病",
	} {
		check("安靜，弱雞，"+rest, matchQuiet)
		check("先停一下，弱雞，"+rest, matchQuiet)
	}
	for _, text := range []string{
		"安靜，弱雞。大家還有問題嗎？", "不用說了，弱雞。大家有沒有問題？", "不用說了，弱雞。下一位是誰？", "先停一下，弱雞。我們看下一頁好嗎？", "安靜，弱雞。那我們繼續，剛剛講到哪裡？", "安靜，弱雞。小明，你覺得呢？",
		"安靜，弱雞！預算是多少？", "安靜，弱雞，我還沒講完。預算是多少？",
	} {
		check(text, matchQuiet)
	}
	for _, rest := range []string{
		"請說明風險", "請說", "你來說", "你講吧", "幫我整理重點", "你可以幫我查嗎",
		"為什麼會延後？", "預算要不要加", "麻煩你翻譯這段", "你覺得怎麼樣", "what about the budget?",
		"剛剛說的預算是多少？", "客戶說什麼時候要？", "上次會議講了什麼？", "這句英文怎麼說？", "你了解這個專案嗎？", "你覺得這樣清楚嗎？",
		"幫我整理剛剛聽到的重點", "幫我查一下不要超過預算的方案", "你回答一下這題", "你來回答這個問題", "你先說", "你來總結",
		"你有什麼建議", "你知道預算多少嗎", "你怎麼看",
	} {
		check("安靜，弱雞，"+rest, matchCall)
		check("不用說了，弱雞，"+rest, matchCall)
	}
}
