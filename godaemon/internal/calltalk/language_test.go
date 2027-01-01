package calltalk

import (
	"testing"
	"time"
)

func TestTheLanguageRuleAndItsReplyAreNotTheUsers(t *testing.T) {
	t0 := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	line := func(id, who, text string, sec float64) Line {
		return Line{ID: id, Who: who, Text: text, At: stamp(t0.Add(time.Duration(sec * float64(time.Second))))}
	}
	rule := func(muted bool) *languageSpan {
		s := &languageSpan{from: t0, to: t0.Add(2 * time.Second)}
		if muted {
			s.muteFrom, s.muteTo = t0.Add(3*time.Second), t0.Add(5*time.Second)
		}
		return s
	}
	for name, c := range map[string]struct {
		lines []Line
		muted bool
		want  []string
	}{
		"alone":              {[]Line{line("a", WhoUser, "请用台湾的中文回答。", 2), line("b", WhoClaude, "好的。", 3), line("c", WhoUser, "看信", 8), line("d", WhoClaude, "有兩封。", 9)}, true, []string{"agm 请用台湾的中文回答。 ", "claude 好的。 dropped", "user 看信 ", "claude 有兩封。 "}},
		"glued":              {[]Line{line("a", WhoUser, "請用台灣的中文回答。幫我看信。", 4), line("b", WhoClaude, "有兩封。", 5)}, false, []string{"user 幫我看信。 ", "claude 有兩封。 "}},
		"said again later":   {[]Line{line("a", WhoUser, "請用台灣的中文回答。", 2), line("b", WhoUser, "請用台灣的中文回答。", 9)}, false, []string{"agm 請用台灣的中文回答。 ", "user 請用台灣的中文回答。 "}},
		"no text of a reply": {[]Line{line("a", WhoUser, "請用台灣的中文回答。", 2), line("b", WhoUser, "看信", 6), line("c", WhoClaude, "有兩封。", 7)}, true, []string{"agm 請用台灣的中文回答。 ", "user 看信 ", "claude 有兩封。 "}},
	} {
		r := Record{StartedAt: stamp(t0), Lines: c.lines}
		s := rule(c.muted)
		if !r.markLanguage(s) || r.markLanguage(s) {
			t.Error(name, "not settled at once")
		}
		for i, l := range r.Lines {
			if got := l.Who + " " + l.Text + " " + l.Delivery; got != c.want[i] {
				t.Error(name, got)
			}
		}
	}
}
