package meeting

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const gluedIntro = "在这场会议里，你的名字是弱鸡。好那我们开始吧，上周的进度先讲一下"

func TestTheGluedIntroductionNeverCallsTheName(t *testing.T) {
	for _, when := range []string{"first dial", "redial"} {
		t.Run(when, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := setup(t)
				start(t, s)
				say := func(mark byte, d time.Duration) (heard int) {
					for range d / (20 * time.Millisecond) {
						time.Sleep(20 * time.Millisecond)
						in := Frame{}
						if mark != 0 {
							in[0], in[1] = mark, 1
						}
						f.call.in <- in
						if out := <-f.out; out[1] != 0 {
							heard++
						}
					}
					return heard
				}
				if _, err := s.press(true, SpeakCalled); err != nil {
					t.Fatal(err)
				}
				if when == "redial" {
					f.captions <- Caption{Who: "user", Text: "先看这里"}
					f.redials <- true
					f.redials <- false
					synctest.Wait()
				}
				say(0, time.Second)
				f.captions <- Caption{Who: "user", Text: gluedIntro, Echo: true}
				if n := say(1, 3*time.Second) + say(0, 13*time.Second); n != 0 {
					t.Errorf("%d frames of the answer to the introduction", n)
				}
				if n := say(2, 2*time.Second) + say(0, 2*time.Second) + say(3, 2*time.Second) + say(0, 2*time.Second); n != 0 {
					t.Errorf("%d frames of answers to talk without the name", n)
				}
				f.captions <- Caption{Who: "user", Text: "弱鸡你说"}
				if n := say(0, 500*time.Millisecond) + say(4, time.Second) + say(0, 2*time.Second); n != 50 {
					t.Errorf("%d of 50 frames after a real call", n)
				}
				if got := s.Captions(0); !strings.Contains(got[len(got)-2].Text+got[len(got)-1].Text, "弱鸡") {
					t.Error(got)
				}
				s.Leave()
				synctest.Wait()
			})
		})
	}
}

func TestACallGluedToTheIntroductionStillCounts(t *testing.T) {
	const intro = "在这场会议里，你的名字是弱鸡"
	m := newNameMatcher(defaultName, nil)
	for text, want := range map[string]bool{
		intro + "。弱鸡，进度如何":       true,
		intro + "弱鸡进度如何":         true,
		"弱鸡听得到吗？" + intro + "。":  true,
		"在這場會議裡，你的名字是弱雞。弱雞，進度如何": true,
		"在这场会议里，你的名字是洛基。若鸡你说":    true,
		intro + "。":    false,
		intro:          false,
		"你的名字是洛基。":     false,
		"在这场会议里，你的名字是": false,
		gluedIntro:     false,
	} {
		if got := calledBesideIntro(m, defaultName, text); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}

func TestEachAnswerIsLoggedWithWhy(t *testing.T) {
	var out bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(before)
	s := newScene(t, SpeakCalled)
	s.user("弱雞")
	s.sound(1, second)
	s.quiet(5 * second)
	s.sound(2, second)
	s.quiet(5 * second)
	s.user("好")
	s.quiet(2 * second)
	s.sound(3, second)
	s.quiet(3 * second)
	s.v.set(SpeakOff, s.now)
	s.sound(4, second)
	s.quiet(3 * second)
	s.v.set(SpeakFree, s.now)
	s.sound(5, second)
	s.v.flush()
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		_, rest, _ := strings.Cut(l, `msg="meeting: answer" `)
		rest, _, _ = strings.Cut(rest, " in_frames=")
		got = append(got, rest)
	}
	want := []string{
		"played=true reason=called duration_ms=1000",
		"played=true reason=follow_up duration_ms=1000",
		"played=false reason=not_called duration_ms=1000",
		"played=false reason=off duration_ms=1000",
		"played=true reason=free duration_ms=1000",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%q", got)
	}
}
