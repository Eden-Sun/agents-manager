package introline

import "testing"

func TestTheLanguageSentenceIsKnownFromWhatPeopleSay(t *testing.T) {
	for text, want := range map[string]bool{
		"請用台灣的中文回答。": true, "请用台湾的中文回答": true, "请用臺灣的中文回答": true, "請用台灣中文回答": true, "請用台灣的": true,
		"用中文回答": false, "請用英文回答": false, "請幫我看一下": false, "": false, "請用台灣的中文回答。幫我看信": false,
	} {
		if IsLanguage(text) != want {
			t.Error(text, !want)
		}
	}
	for text, want := range map[string]string{
		"請用台灣的中文回答。幫我看信。": "幫我看信。", "请用台湾的中文回答，hello": "hello", "請用台灣中文回答幫我看信": "幫我看信",
		"請用台灣的中文回答。": "", "幫我看一下今天的信件有哪些": "",
	} {
		if rest, ok := AfterLanguage(text); ok != (want != "") || ok && rest != want {
			t.Error(text, rest, ok)
		}
	}
}
