package introline

import "testing"

func TestSentenceCombinesNameAndStyle(t *testing.T) {
	if got := Sentence("弱雞", ""); got != "在這場會議裡，你的名字是弱雞。"+Rules {
		t.Errorf("empty style: %q", got)
	}
	if got := Sentence("弱雞", "請用柔和的女聲，用台灣的說法"); got != "在這場會議裡，你的名字是弱雞。請用柔和的女聲，用台灣的說法。"+Rules {
		t.Errorf("with style: %q", got)
	}
	if got := Sentence("弱雞", "請用柔和的女聲，用台灣的說法。"); got != "在這場會議裡，你的名字是弱雞。請用柔和的女聲，用台灣的說法。"+Rules {
		t.Errorf("trailing period: %q", got)
	}
}

func TestOnlyTheSpokenSentenceIsTheIntroduction(t *testing.T) {
	for name, texts := range map[string]map[string]bool{
		"弱雞": {
			"在这场会议里，你的名字是若姬。": true, "在這場會議裡，你的名字是弱雞。": true, "这场会议里你的名字是洛基": true,
			"在这场会议里，": false, "你的名字是洛基。": false, "你的名字是小王。": false, "在这场会议里，你的名字是": false,
			"在這場會議裡，請列出名字": false, "在这场会议里，请列出名字是什么意思": false, "在这场会议里，我的名字是小王。": false, "在这场会议里，你的名字很好听": false,
			"在这场会议里，你先说明资料库。": false, "在这场会议里你的同事很多": false, "你的名字是什么？": false, "在这场会议里，你的名字是什么？": false,
			"在这场会议里，你的名字是洛基，请离开。": false, "今天，你的名字是洛基": false, "弱雞，離開會議": false, "": false,
			"请用柔和的女声，用台湾的说法。": false,
		},
		"Old Joe the Second": {"在这场会议里，你的名字是欧乔。": true, "在這場會議裡，你的名字是 Old Joe the 2nd": true},
		"誰誰":                 {"在这场会议里，你的名字是谁谁。": true},
	} {
		for text, want := range texts {
			if Is(name, "", text) != want {
				t.Errorf("%q as the introduction of %q: want %v", text, name, want)
			}
		}
	}
}

func TestStyleSentenceWholeAndParts(t *testing.T) {
	const style = "請用柔和的女聲，用台灣的說法"
	for text, want := range map[string]bool{
		"在这场会议里，你的名字是洛基。请用柔和的女声，用台湾的说法。": true,
		"在这场会议里，你的名字是洛基。请用柔和的女声，用台湾的说法，": true,
		"在這場會議裡，你的名字是弱雞。請用柔和的女聲，用台灣的說法。": true,
		"在这场会议里，你的名字是弱鸡。":                true,
		"请用柔和的女声，用台湾的说法，":                true,
		"请用柔和的女声用台湾的说话":                  true,
		"在这场会议里，你的名字是洛基，请离开。":            false,
		"在这场会议里，你的名字是什么？":                false,
		"请用中文回答": false,
		"用台湾的时间": false,
		"请用柔和的女声，用台湾的说法，然后帮我查一下今天的会议议程": false,
		"弱雞，離開會議": false,
	} {
		if Is("弱雞", style, text) != want {
			t.Errorf("%q with style: want %v", text, want)
		}
	}
}
