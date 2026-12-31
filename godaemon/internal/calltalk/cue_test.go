package calltalk

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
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
		"the cue and the answer":   {[]Line{line(time.Second, WhoUser, "请用中文。"), line(2*time.Second, WhoClaude, "嗨！")}, []string{WhoAGM, WhoClaude}},
		"other words, silent user": {[]Line{line(time.Second, WhoUser, "幫我看部署狀態")}, []string{WhoAGM}},
		"said before the cue":      {[]Line{line(-500*time.Millisecond, WhoUser, "請用中文")}, []string{WhoUser}},
		"said much later":          {[]Line{line(time.Minute, WhoUser, "請用中文")}, []string{WhoUser}},
		"said again":               {[]Line{line(time.Second, WhoUser, "請用中文"), line(3*time.Second, WhoUser, "請用中文")}, []string{WhoAGM, WhoUser}},
	} {
		r := Record{Lines: c.lines}
		cues := []span{{from: from, to: from.Add(time.Second)}}
		r.markCues(cues, from.Add(time.Hour), false)
		if r.markCues(cues, from.Add(time.Hour), false) {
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
		"cue and more words":                  {[]Line{line(at, "请用中文，顺便看部署")}, 0, []string{WhoUser}},
		"known spelling after the user spoke": {[]Line{line(at, "請用中文。")}, 2100 * time.Millisecond, []string{WhoAGM}},
		"user spoke just before the cue":      {[]Line{line(at, "喂")}, -time.Second, []string{WhoUser}},
		"words beat timing":                   {[]Line{line(at, "请指说开。"), line(3*time.Second, "請用中文")}, 0, []string{WhoUser, WhoAGM}},
		"later than 2 s after the cue":        {[]Line{line(4100*time.Millisecond, "请指说开。")}, 0, []string{WhoUser}},
		"just within 2 s of the cue":          {[]Line{line(4*time.Second, "请指说开。")}, 0, []string{WhoAGM}},
		"spelled cue after the 2 s":           {[]Line{line(5*time.Second, "請用中文")}, 0, []string{WhoAGM}},
		"twice the length of the cue":         {[]Line{line(at, strings.Repeat("啊", 8))}, 0, []string{WhoAGM}},
		"longer than twice the cue":           {[]Line{line(at, strings.Repeat("啊", 9)+"。")}, 0, []string{WhoUser}},
	} {
		r := Record{Lines: c.lines}
		var heard time.Time
		if c.heard != 0 {
			heard = from.Add(c.heard)
		}
		cues := []span{{from: from, to: from.Add(2 * time.Second), userAt: func() time.Time { return heard }}}
		r.markCues(cues, from.Add(time.Hour), false)
		saved, err := r.content()
		if err != nil {
			t.Fatal(err)
		}
		var again Record
		if err := serdejson.UnmarshalStringWithOptions(saved, &again, serdejson.UnmarshalOptions{DefaultMissingFields: true}); err != nil {
			t.Fatal(err)
		}
		heard = from.Add(time.Second)
		if r.markCues(cues, from.Add(time.Hour), false) || again.markCues(cues, from.Add(time.Hour), false) {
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

func TestTimingWaitsForTheSlackAndClaimsOneLineWhateverTheOrder(t *testing.T) {
	from := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	line := func(after time.Duration, text string) Line {
		return Line{At: stamp(from.Add(after)), Who: WhoUser, Text: text}
	}
	var heard time.Time
	cues := []span{{from: from, to: from.Add(2 * time.Second), userAt: func() time.Time { return heard }}}
	at := from.Add(2500 * time.Millisecond)
	r := Record{Lines: []Line{line(2500*time.Millisecond, "喂")}}
	if r.markCues(cues, at.Add(499*time.Millisecond), false) {
		t.Fatal("claimed inside the slack")
	}
	heard = at.Add(400 * time.Millisecond)
	if r.markCues(cues, at.Add(time.Second), false) || r.markCues(cues, at.Add(time.Second), true) {
		t.Fatal("claimed although the user made a sound inside the slack")
	}
	heard = time.Time{}
	if !r.markCues(cues, at, true) {
		t.Fatal("not decided at the end of the call")
	}
	r.Lines = append([]Line{line(2200*time.Millisecond, "请指说开。"), line(2300*time.Millisecond, "請用中文")}, r.Lines...)
	if r.markCues(cues, at.Add(time.Hour), false) || r.Lines[0].Who != WhoUser || r.Lines[1].Who != WhoUser || r.Lines[2].Who != WhoAGM {
		t.Fatalf("a second line was claimed: %+v", r.Lines)
	}
}

func TestTheOpeningLineIsNeverTakenForTheHint(t *testing.T) {
	from := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	opening := Line{ID: "call:c1" + openingID, At: stamp(from), Who: WhoAGM, Text: introline.Opening}
	r := Record{Lines: []Line{opening, {ID: "u1", At: stamp(from.Add(time.Second)), Who: WhoUser, Text: "請用中文。"}, {ID: "u2", At: stamp(from.Add(2 * time.Second)), Who: WhoClaude, Text: "好的。"}}}
	if !r.markCues([]span{{from: from, to: from.Add(time.Second)}}, from.Add(time.Hour), false) {
		t.Fatal("the hint was not claimed")
	}
	if r.Lines[0] != opening || r.Lines[1].Who != WhoAGM || r.Lines[2].Who != WhoClaude {
		t.Fatalf("%+v", r.Lines)
	}
}
