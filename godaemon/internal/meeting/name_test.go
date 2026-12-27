package meeting

import "testing"

func TestCaptionSpellings(t *testing.T) {
	m := newNameMatcher(defaultName, nil)
	for _, text := range []string{"弱肌", "落雞", "請若，基回答", "弱, 鸡你說", "弱琪", "若琦", "弱晶", "弱智機", "RUO ji", "請ruoji回答"} {
		if !m.in(text) {
			t.Errorf("missed %q", text)
		}
	}
	for _, text := range []string{"肉雞", "弱智", "弱氣", "若只", "若其", "邏，輯", "ruo jitter", "bruo ji", "巡邏記帳", "文字落進輸入列", "若記憶體", "若既有", "若記有", "若今天", "承諾幾點"} {
		if m.in(text) {
			t.Errorf("accepted %q", text)
		}
	}
}
