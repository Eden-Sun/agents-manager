package introline

import "testing"

func TestOnlyTheSpokenSentenceIsTheIntroduction(t *testing.T) {
	for name, texts := range map[string]map[string]bool{
		"弱雞": {
			"在这场会议里，你的名字是若姬。": true, "在這場會議裡，你的名字是弱雞。": true, "这场会议里你的名字是洛基": true,
			"你的名字是洛基。": true, "里，你的名字是肉鸡。": true,
			"在这场会议里，": false, "在这场会议里，你先说明资料库。": false, "在这场会议里，请离开": false, "在这场会议里你的同事很多": false,
			"你的名字是什么？": false, "你的名字很好听": false, "你的名字是": false, "弱雞，離開會議": false, "請離開這場會議": false,
			"請你說明一下為什麼資料庫裡你的名字是洛基": false, "你的名字是洛基，请把资料库的索引说明一下。": false,
			"在这场会议里，你的名字是洛基，请把资料库的索引说明一下，然后离开。": false, "": false,
		},
		"Old Joe the Second": {"在这场会议里，你的名字是欧乔。": true, "你的名字是 Old Joe the 2nd": true, "在这场会议里，我们先看资料库。": false},
		"誰誰":                 {"在这场会议里，你的名字是谁谁。": true},
	} {
		for text, want := range texts {
			if Is(name, text) != want {
				t.Errorf("%q as the introduction of %q: want %v", text, name, want)
			}
		}
	}
}
