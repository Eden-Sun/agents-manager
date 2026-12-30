package introline

import "testing"

func TestOnlyTheCueAndItsKnownMishearingsAreTheCue(t *testing.T) {
	for text, want := range map[string]bool{
		"請打個招呼。": true, "请打个招呼，": true, "请答个招呼。": true,
		"打個招呼": false, "請打個招呼就好": false, "你可以請打個招呼嗎？": false, "请只说嗨。": false, "": false,
	} {
		if IsCue(text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}

func TestALineWithTheCueAndMoreWordsIsKnown(t *testing.T) {
	for text, want := range map[string]bool{"請打個招呼。": false, "請打個招呼，再看部署": true, "看部署": false} {
		if HoldsMore(text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}
