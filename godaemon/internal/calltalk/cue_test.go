package calltalk

import (
	"slices"
	"testing"
	"time"
)

func TestOnlyTheCueLineInItsWindowIsAGMs(t *testing.T) {
	from := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	line := func(after time.Duration, who, text string) Line {
		return Line{At: stamp(from.Add(after)), Who: who, Text: text}
	}
	for name, c := range map[string]struct {
		lines []Line
		want  []string
	}{
		"the cue and the answer": {[]Line{line(time.Second, WhoUser, "请只说嗨。"), line(2*time.Second, WhoClaude, "嗨！")}, []string{WhoAGM, WhoClaude}},
		"a mishearing":           {[]Line{line(time.Second, WhoUser, "请指出“嗨”，")}, []string{WhoAGM}},
		"another mishearing":     {[]Line{line(time.Second, WhoUser, "请直说嗨。")}, []string{WhoAGM}},
		"a real sentence":        {[]Line{line(time.Second, WhoUser, "幫我看一下部署狀態")}, []string{WhoUser}},
		"said before the cue":    {[]Line{line(-500*time.Millisecond, WhoUser, "請只說嗨")}, []string{WhoUser}},
		"said much later":        {[]Line{line(time.Minute, WhoUser, "請只說嗨")}, []string{WhoUser}},
		"said again":             {[]Line{line(time.Second, WhoUser, "請只說嗨"), line(3*time.Second, WhoUser, "請只說嗨")}, []string{WhoAGM, WhoUser}},
	} {
		r := Record{Lines: c.lines}
		cues := []span{{from: from, to: from.Add(time.Second)}}
		r.markCues(cues)
		if r.markCues(cues) {
			t.Errorf("%s: changes on a second pass", name)
		}
		var got []string
		for _, l := range r.Lines {
			got = append(got, l.Who)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v", name, got)
		}
	}
}
