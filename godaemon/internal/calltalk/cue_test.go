package calltalk

import (
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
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
		"the cue and the answer":   {[]Line{line(time.Second, WhoUser, "请跟使用者打个招呼。"), line(2*time.Second, WhoClaude, "嗨！")}, []string{WhoAGM, WhoClaude}},
		"other words, silent user": {[]Line{line(time.Second, WhoUser, "幫我看一下部署狀態")}, []string{WhoAGM}},
		"said before the cue":      {[]Line{line(-500*time.Millisecond, WhoUser, "請跟使用者打個招呼")}, []string{WhoUser}},
		"said much later":          {[]Line{line(time.Minute, WhoUser, "請跟使用者打個招呼")}, []string{WhoUser}},
		"said again":               {[]Line{line(time.Second, WhoUser, "請跟使用者打個招呼"), line(3*time.Second, WhoUser, "請跟使用者打個招呼")}, []string{WhoAGM, WhoUser}},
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

func TestTheFirstLineIsTheCueByTimingUnlessTheUserMadeASound(t *testing.T) {
	from := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	line := func(after time.Duration, text string) Line {
		return Line{At: stamp(from.Add(after)), Who: WhoUser, Text: text}
	}
	const at = 2500 * time.Millisecond
	for name, c := range map[string]struct {
		lines []Line
		heard time.Duration
		want  []string
	}{
		"misheard, silent user":               {[]Line{line(at, "请指说开。")}, 0, []string{WhoAGM}},
		"misheard, user spoke after":          {[]Line{line(at, "请指说开。")}, 2100 * time.Millisecond, []string{WhoUser}},
		"misheard, user spoke much later":     {[]Line{line(at, "请指说开。")}, 5 * time.Second, []string{WhoAGM}},
		"no cue line, the user's first one":   {[]Line{line(4*time.Second, "幫我看部署")}, 3 * time.Second, []string{WhoUser}},
		"cue and more words":                  {[]Line{line(at, "请跟使用者打个招呼，顺便看部署")}, 0, []string{WhoUser}},
		"known spelling after the user spoke": {[]Line{line(at, "請跟使用者打個招呼。")}, 2100 * time.Millisecond, []string{WhoAGM}},
		"user spoke just before the cue":      {[]Line{line(at, "喂")}, -time.Second, []string{WhoUser}},
		"only one by timing":                  {[]Line{line(at, "请指说开。"), line(3*time.Second, "請跟使用者打個招呼")}, 0, []string{WhoAGM, WhoUser}},
	} {
		r := Record{Lines: c.lines}
		var heard time.Time
		if c.heard != 0 {
			heard = from.Add(c.heard)
		}
		cues := []span{{from: from, to: from.Add(2 * time.Second), userAt: func() time.Time { return heard }}}
		r.markCues(cues)
		saved, err := r.content()
		if err != nil {
			t.Fatal(err)
		}
		var again Record
		if err := serdejson.UnmarshalStringWithOptions(saved, &again, serdejson.UnmarshalOptions{DefaultMissingFields: true}); err != nil {
			t.Fatal(err)
		}
		heard = from.Add(time.Second)
		if r.markCues(cues) || again.markCues(cues) {
			t.Errorf("%s: changes on a second pass", name)
		}
		var got, reloaded []string
		for i, l := range r.Lines {
			got, reloaded = append(got, l.Who), append(reloaded, again.Lines[i].Who)
		}
		if !slices.Equal(got, c.want) || !slices.Equal(reloaded, c.want) {
			t.Errorf("%s: %v, reloaded %v", name, got, reloaded)
		}
	}
}
