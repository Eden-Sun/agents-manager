package screen

import "testing"

func TestComposerIsIdleOnlyWhenTheCursorIsTheWholeInputRow(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		want  bool
	}{
		{"bare cursor", []string{"❯"}, true},
		{"cursor inside the box rules", []string{"╭──────────╮", "│ ❯ │", "╰──────────╯"}, true},
		{"chevron form", []string{"› "}, true},
		{"cursor with typed text", []string{"│ ❯ hello │"}, false},
		{"menu row under a dialog", []string{"❯ 1. Yes"}, false},
		{"no cursor line", []string{"  working…", "esc to interrupt"}, false},
		{"empty screen", nil, false},
		{"cursor found among other rows", []string{"output", "❯", "more"}, true},
	}
	for _, c := range cases {
		if got := ComposerIsIdle(c.lines); got != c.want {
			t.Errorf("%s: ComposerIsIdle(%q) = %v, want %v", c.name, c.lines, got, c.want)
		}
	}
}
