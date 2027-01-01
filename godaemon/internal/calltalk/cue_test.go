package calltalk

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

func TestTheShareCueIsSavedAsAGManOwnLine(t *testing.T) {
	at := time.Now().UTC()
	for name, c := range map[string]struct {
		text string
		cut  int
		want string
	}{
		"whole":               {"你的投影片已经停止分享。", 0, WhoAGM},
		"the other direction": {"你的投影片已经开始分享。", 0, WhoUser},
		"cut":                 {"你的投影", 6, WhoAGM},
		"a start, not cut":    {"你的投影", 0, WhoUser},
		"more than was said":  {"你的投影片已经停止", 6, WhoUser},
		"somebody's own line": {"投影片什麼時候停止分享", 6, WhoUser},
	} {
		r := Record{Lines: []Line{{ID: "a", At: stamp(at), Who: WhoUser, Text: c.text, Speaker: "x"}}}
		r.markRepeats([]span{{from: at.Add(-time.Second), to: at, share: introline.Stopped, cut: c.cut}})
		if r.Lines[0].Who != c.want {
			t.Error(name, r.Lines[0].Who)
		}
	}
}

func TestTalkSavedOntoACutShareSentenceStaysTheSpeakersWithoutIt(t *testing.T) {
	at := time.Now().UTC()
	line := func(id, text string, after time.Duration) Line {
		return Line{ID: id, At: stamp(at.Add(after)), Who: WhoUser, Text: text, Speaker: "x"}
	}
	r := Record{Lines: []Line{line("a", "你的投影片弱雞，今天天氣如何", 8*time.Second)}}
	spans := []span{{from: at.Add(-time.Second), to: at, share: introline.Sharing, cut: 8}}
	if !r.markRepeats(spans) {
		t.Fatal("unchanged")
	}
	r.Lines = append(r.Lines, line("b", "你的投影片字太小了", 9*time.Second))
	if r.markRepeats(spans) || r.Lines[0] != line("a", "弱雞，今天天氣如何", 8*time.Second) || r.Lines[1].Text != "你的投影片字太小了" {
		t.Fatal(r.Lines)
	}
	r = Record{Lines: []Line{line("a", "大家好", time.Second), line("b", "你的投影片弱雞", 2*time.Second)}}
	if r.markRepeats([]span{{from: at.Add(-time.Second), to: at, share: introline.Sharing, cut: 8}}) {
		t.Fatal("another line came first", r.Lines)
	}
}
