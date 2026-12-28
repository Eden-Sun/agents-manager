package meeting

import "testing"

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
		"洛基，你觉得呢？", "弱鸡是用客户有几个据点。", "下一个版本什么时候发布？洛基。", "洛基的女士是谁？",
		"我们洛基说一下，资料库换成什么了？", "会议后用讨论还是见面？若基米说。", "洛基，请你说明一下。", "洛基，现在几点？",
		"弱鸡听得到吗？", "刚刚那一题，若基米来回答。", "这个专案是做什么的？洛基可以介绍一下吗？", "这个我不确定，问问看弱鸡。",
		"喂，洛基，", "可以请洛基再说一次吗？", "所以结论是什么？洛基。", "谢谢你，洛基。",
		"大家等一下，若基有话要说。", "若姬若姬，听得到吗？", "所以结论是什么？弱鸡。", "大家等一下，洛基有话要说。",
		"若姬昨天说会入建议用见面。我觉得可以。", "上次若姬给的整理我还没看完。", "若即若离，听得到吗？", "弱鸡是用客户有几个据点？",
		"我们请若基说一下资料库换成什么了。", "刚刚那一题，若基你来回答。", "这个专案是做什么的？若姬可以介绍一下吗？", "这个我不确定。问问看若基。",
		"洛基用字附有几个句点。", "这个我不确定。问问看，洛基。", "我们请洛基说一下资料库换成什么了。", "会入镜档案还是界面？洛基，你说。",
		"下一个版本什么时候发布？弱鸡。", "洛基，负责的工程师是谁？", "汇入要用档案还是界面？洛基，你说。", "弱鸡，你觉得呢？",
	} {
		if !m.in(text) || spokenLeave(text, m) {
			t.Errorf("%q: named %v, leave %v", text, m.in(text), spokenLeave(text, m))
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
