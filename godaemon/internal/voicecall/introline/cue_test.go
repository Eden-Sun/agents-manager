package introline

import "testing"

func TestOnlyTheCueAndItsKnownMishearingsAreTheCue(t *testing.T) {
	for text, want := range map[string]bool{
		"請只說嗨。": true, "请只说嗨。": true, `请只说"嗨"，`: true, "请指出“嗨”，": true, "請指出嗨": true, "请直说嗨。": true,
		"嗨": false, "只說嗨": false, "請只說嗨就好": false, "你可以請他說嗨嗎？": false, "幫我指出嗨這個字在哪裡": false, "": false,
	} {
		if IsCue(text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}
