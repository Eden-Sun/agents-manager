package agyscreen

import "testing"

func TestFeedbackSurveySpanFindsTheBottomSurvey(t *testing.T) {
	screen := "❯ 幫我查\n● 結果如下\n─────\nHow's the CLI experience so far?\n[1] Good  [2] Fine  [3] Bad  [0] Skip\n? for shortcuts\n"
	top, bottom, ok := FeedbackSurveySpan(screen)
	if !ok || top != 3 || bottom != 4 {
		t.Errorf("FeedbackSurveySpan = (%d, %d, %v), want (3, 4, true)", top, bottom, ok)
	}
}

func TestFeedbackSurveySpanIgnoresASurveyFollowedByReply(t *testing.T) {
	screen := "How's the CLI experience so far?\n[1] Good  [2] Fine  [3] Bad  [0] Skip\n● 好的，接著跑測試\n"
	if _, _, ok := FeedbackSurveySpan(screen); ok {
		t.Error("survey followed by reply text counted as a span")
	}
}
