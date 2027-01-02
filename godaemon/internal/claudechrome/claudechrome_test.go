package claudechrome

import (
	"slices"
	"testing"
)

func TestSetAddsAndRemovesOnlyTheChromeFlag(t *testing.T) {
	for _, c := range []struct {
		in   []string
		on   bool
		want []string
	}{
		{nil, true, []string{"--chrome"}},
		{nil, false, []string{}},
		{[]string{"-x", "--", "y"}, true, []string{"--chrome", "-x", "--", "y"}},
		{[]string{"--chrome", "-x"}, true, []string{"--chrome", "-x"}},
		{[]string{"-x", "--no-chrome"}, true, []string{"--chrome", "-x"}},
		{[]string{"-x", "--chrome", "y"}, false, []string{"-x", "y"}},
		{[]string{"--no-chrome"}, false, []string{"--no-chrome"}},
	} {
		got := Set(c.in, c.on)
		if !slices.Equal(got, c.want) || On(got) != c.on {
			t.Errorf("Set(%v, %v) = %v, want %v", c.in, c.on, got, c.want)
		}
	}
}

func TestUnchangedSeesEveryWayToFlipOrHideTheFlag(t *testing.T) {
	on := []string{"--chrome", "-x"}
	for _, c := range []struct {
		before, after []string
		want          bool
	}{
		{nil, []string{"-x"}, true},
		{on, []string{"--chrome", "-y", "z"}, true},
		{nil, on, false},
		{on, []string{"-x"}, false},
		{on, []string{"--chrome", "--no-chrome"}, false},
		{on, []string{"--name", "--chrome"}, false},
		{nil, []string{"--chrome=true"}, false},
		{[]string{"--no-chrome"}, nil, false},
		{nil, []string{"--settings", `{"env":{"CLAUDE_CODE_ENABLE_CFC":"1"}}`}, false},
		{nil, []string{"--settings", "{}"}, true},
	} {
		if got := Unchanged(c.before, c.after); got != c.want {
			t.Errorf("Unchanged(%v, %v) = %v", c.before, c.after, got)
		}
	}
}

func TestMentionsAlsoReadsTheEnvSwitch(t *testing.T) {
	if !Mentions(nil, map[string]string{"CLAUDE_CODE_ENABLE_CFC": "1"}) || !Mentions([]string{"--no-chrome"}, nil) || Mentions([]string{"-x"}, map[string]string{"A": "1"}) {
		t.Fatal("mentions")
	}
}
