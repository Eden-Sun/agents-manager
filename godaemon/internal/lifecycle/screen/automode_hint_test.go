package screen

import "testing"

func TestAutoModeBlockedChoicesMatchesHintForms(t *testing.T) {
	cases := []struct {
		line   string
		once   bool
		always bool
	}{
		{"ctrl+x o to allow once", true, false},
		{"ctrl+x y to always allow it", false, true},
		{"ctrl+x o to allow once · ctrl+x y to always allow", true, true},
		{"CTRL+X O TO ALLOW ONCE", true, false},
		{"Ctrl+X Y", false, true},
		{"press ctrl+xo or ctrl+xy", true, true},
		{"ctrl+x yes", false, false},
		{"xctrl+x o", false, false},
		{"ctrl+x ctrl+s to send now", false, false},
		{"ctrl+x a to always deliver", false, false},
		{"", false, false},
	}
	for _, c := range cases {
		once, always := AutoModeBlockedChoices(c.line)
		if once != c.once || always != c.always {
			t.Errorf("%q = (%v, %v), want (%v, %v)", c.line, once, always, c.once, c.always)
		}
	}
}
