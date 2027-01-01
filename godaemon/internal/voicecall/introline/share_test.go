package introline

import "testing"

func TestTalkWrittenOntoACutShareSentenceIsSeparated(t *testing.T) {
	for _, c := range []struct {
		text string
		cut  int
		rest string
		own  bool
	}{
		{"你的投影片弱雞，今天天氣如何", 8, "弱雞，今天天氣如何", true},
		{"你的投影片，弱雞，今天天氣如何", 8, "弱雞，今天天氣如何", true},
		{"你的投影片已經 hello", 8, "hello", true},
		{"你的投影片已经开始分享弱鸡", 11, "弱鸡", true},
		{"你的投影片", 8, "你的投影片", false},
		{"你的投影片已經弱雞", 5, "你的投影片已經弱雞", false},
		{"你的意思是什麼", 11, "你的意思是什麼", false},
		{"你弱雞", 4, "你弱雞", false},
		{"弱雞，你的投影片呢", 8, "弱雞，你的投影片呢", false},
		{"", 8, "", false},
	} {
		if rest, own := AfterCutShare(Sharing, c.text, c.cut); rest != c.rest || own != c.own {
			t.Errorf("%q cut at %d: %q %v", c.text, c.cut, rest, own)
		}
	}
}
