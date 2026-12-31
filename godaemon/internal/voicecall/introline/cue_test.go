package introline

import "testing"

func TestOnlyTheCueAndItsKnownMishearingsAreTheCue(t *testing.T) {
	for text, want := range map[string]bool{
		"請用中文。": true, "请用中文，": true,
		"中文": false, "請用中文就好": false, "你可以請用中文嗎？": false, "请只说中文。": false, "": false,
	} {
		if IsCue(text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}

func TestALineWithTheCueAndMoreWordsIsKnown(t *testing.T) {
	for text, want := range map[string]bool{"請用中文。": false, "請用中文，再看部署": true, "看部署": false} {
		if HoldsMore(text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}
