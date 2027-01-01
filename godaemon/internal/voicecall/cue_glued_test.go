package voicecall

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

func TestTalkOverTheShareSentenceIsHeardWithoutTheSentence(t *testing.T) {
	r := talkCall(t, "", 0, MeetingCall{Name: "弱雞"})
	r.c.Listen(true)
	done, ok := r.c.Cue(introline.Sharing, sentence(125))
	if !ok {
		t.Fatal("refused")
	}
	eventually(t, "not played", func() bool {
		r.c.mu.Lock()
		defer r.c.mu.Unlock()
		return len(r.c.cue.frames) <= 85
	})
	r.c.Mic(r.l, pcm(100, 1), time.Now())
	if end := <-done; end != CueInterrupted {
		t.Fatal(end)
	}
	const first = "User (voice): 你的投影片弱雞，今天天氣如何\n\n"
	r.show("glued", first, "u:弱雞，今天天氣如何")
	r.show("once", first+"User (voice): 你的投影片字太小了\n\n", "u:你的投影片字太小了")
}

func TestOnlyTheFirstCaptionAfterTheCutIsSeparated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const glued, rest = "你的投影片弱雞", "弱雞"
		cut := func() *Call {
			c := cueCall(&cueTalk{})
			c.Cue(introline.Sharing, sentence(125))
			for range 50 {
				c.cueFrame()
			}
			c.mic.push(pcm(100, 1))
			c.cueFrame()
			return c
		}
		c := cut()
		time.Sleep(introline.CutLate + time.Second)
		if c.takeCueLocked("你的投影片") || c.withoutCutCueLocked(glued) != rest {
			t.Fatal("a long request ends after the window of a bare fragment")
		}
		c = cut()
		if c.withoutCutCueLocked("大家好") != "大家好" || c.withoutCutCueLocked(glued) != glued {
			t.Fatal("another caption came first")
		}
		c = cut()
		time.Sleep(introline.Late)
		if c.withoutCutCueLocked(glued) != glued {
			t.Fatal("after its window")
		}
		c = cueCall(&cueTalk{})
		c.Cue(introline.Sharing, sentence(1))
		c.cueFrame()
		if c.withoutCutCueLocked(glued) != glued {
			t.Fatal("a sentence that was not cut")
		}
	})
}
