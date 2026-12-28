package meeting

import (
	"testing"
	"testing/synctest"
)

func TestNamedLeaveCaption(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		defer s.Leave()
		listening(t, s)
		f.captions <- Caption{Who: "user", Text: "弱雞，請離開會議"}
		synctest.Wait()
		if got := s.Current().EndReason; got != "left_by_voice" {
			t.Errorf("end reason %q", got)
		}
	})
}

func TestLeaveAddress(t *testing.T) {
	for _, tc := range []struct {
		name    nameMatcher
		yes, no []string
	}{
		{newNameMatcher(defaultName, nil),
			[]string{"弱雞，請離開會議", "離開會議，若基", "諾雞，你可以離開了", "你先离开吧，洛金", "离开这场会议", "请离开这场会议，弱 鸡", "RUO Ji, please leave the meeting", "leave the meeting, CLAUDE", "弱，肌，请离开", "弱智機，請離開", "請離開，肉雞", "你先離開吧，弱琪"},
			[]string{"他請離開會議的人等一下", "請離開會議後再回來", "不要離開會議", "弱雞，不要離開會議", "弱雞，請離開會議後再回來", "說若基請離開", "請離開，洛金和我", "邏輯請離開", "弱雞請離開弱雞", "請離開，雞肉"}},
		{newNameMatcher("Old Joe", nil), []string{"Old Joe，請離開", "leave the meeting, old joe", "Claude，請離開"}, []string{"若基，請離開", "請離開，弱雞", "請離開，old joey"}},
		{newNameMatcher("小克", []string{"nuo ji"}), []string{"小 克，请离开", "請離開，諾雞"}, []string{"洛金，請離開", "弱雞，請離開", "ruo ji，請離開"}},
	} {
		for _, text := range tc.yes {
			if !spokenLeave(text, tc.name) {
				t.Errorf("missed %q", text)
			}
		}
		for _, text := range tc.no {
			if spokenLeave(text, tc.name) {
				t.Errorf("accepted %q", text)
			}
		}
	}
}

func TestExitNeedsDirectAddress(t *testing.T) {
	name := newNameMatcher(defaultName, nil)
	for _, words := range []string{"退出", "你可以退出了", "可以退出了", "請退出", "你先退出", "請你退出", "请退出", "请你退出"} {
		for _, line := range []string{"弱雞，" + words, "嗨，弱鸡，" + words + "吧", "Claude，" + words + "，谢谢"} {
			if !spokenLeave(line, name) {
				t.Errorf("missed %q", line)
			}
		}
		for _, line := range []string{words, "他說「弱雞，" + words + "」", "弱雞，" + words + "之後再回來", "「弱雞，" + words + "」", "弱雞，不要" + words} {
			if spokenLeave(line, name) {
				t.Errorf("accepted %q", line)
			}
		}
	}
}
