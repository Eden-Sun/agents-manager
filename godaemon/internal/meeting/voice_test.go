package meeting

import (
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type scene struct {
	t       *testing.T
	v       *voice
	now     time.Time
	out     []byte
	seen    []Caption
	records []*answer
}

func newScene(t *testing.T, mode string) *scene {
	s := &scene{t: t, v: newVoice(newNameMatcher(defaultName, nil)), now: time.Unix(1000, 0)}
	s.v.fresh = false
	s.v.set(mode, s.now)
	return s
}

func (s *scene) sound(mark byte, d time.Duration) {
	for ; d > 0; d -= 20 * time.Millisecond {
		var f Frame
		if mark != 0 {
			f[0], f[1] = mark, 1
		}
		s.now = s.now.Add(20 * time.Millisecond)
		out := s.v.next(&f, s.now)
		s.take()
		if out[1] != 0 {
			s.out = append(s.out, out[0])
		}
		if len(s.v.held) > 2*heldFrames {
			s.t.Fatalf("%d frames held", len(s.v.held))
		}
	}
}

func (s *scene) quiet(d time.Duration) { s.sound(0, d) }
func (s *scene) user(text string)      { s.v.user(text, "", nil, s.now) }
func (s *scene) claude(text string) {
	s.v.claude(Caption{Who: "claude", Text: text}, s.now)
	s.take()
}

func (s *scene) heard(want map[byte]time.Duration, unheard ...string) {
	s.t.Helper()
	s.quiet(3 * time.Second)
	got := map[byte]time.Duration{}
	for _, m := range s.out {
		got[m] += 20 * time.Millisecond
	}
	for m := range byte(20) {
		if got[m] != want[m] {
			s.t.Errorf("answer %d: %v heard, want %v", m, got[m], want[m])
		}
	}
	if !slices.IsSorted(s.out) {
		s.t.Error("sound out of order")
	}
	var marked []string
	for _, c := range s.seen {
		if c.Unheard {
			marked = append(marked, c.Text)
		}
	}
	if !slices.Equal(marked, unheard) {
		s.t.Errorf("unheard %q, want %q", marked, unheard)
	}
}

type lengths = map[byte]time.Duration

const second = time.Second

func TestSpeakingOnlyWhenCalled(t *testing.T) {
	for name, play := range map[string]func(*scene){
		"caption first": func(s *scene) {
			s.user("弱雞，現在進度怎麼樣？")
			s.quiet(900 * time.Millisecond)
			s.sound(1, 2*second)
			s.claude("a")
			s.heard(lengths{1: 2 * second})
		},
		"caption first without the name": func(s *scene) {
			s.user("現在進度怎麼樣？")
			s.quiet(900 * time.Millisecond)
			s.sound(1, 2*second)
			s.claude("a")
			s.heard(nil, "a")
		},
		"sound first": func(s *scene) {
			s.quiet(second)
			s.sound(1, 140*time.Millisecond)
			s.user("洛基，你在嗎")
			s.sound(1, second)
			s.claude("a")
			s.heard(lengths{1: 1140 * time.Millisecond})
		},
		"short answer ends before its caption": func(s *scene) {
			s.sound(1, 300*time.Millisecond)
			s.quiet(400 * time.Millisecond)
			s.user("若基")
			s.heard(lengths{1: 300 * time.Millisecond})
		},
		"sound first without the name": func(s *scene) {
			s.sound(1, 140*time.Millisecond)
			s.user("你在嗎")
			s.sound(1, 2*second)
			s.claude("a")
			s.heard(nil, "a")
		},
		"no caption": func(s *scene) {
			s.sound(1, 3*second)
			s.claude("a")
			s.heard(nil, "a")
		},
		"caption after the wait": func(s *scene) {
			s.sound(1, 1700*time.Millisecond)
			s.user("弱鸡")
			s.sound(1, second)
			s.claude("a")
			s.heard(nil, "a")
		},
		"two utterances, name only in the first": func(s *scene) {
			s.user("弱雞")
			s.quiet(second)
			s.user("上週的測試結果是什麼")
			s.quiet(800 * time.Millisecond)
			s.sound(1, second)
			s.claude("a")
			s.heard(lengths{1: second})
		},
		"two utterances, name in the second one after the sound": func(s *scene) {
			s.user("等一下")
			s.quiet(second)
			s.sound(1, 100*time.Millisecond)
			s.user("諾基你說")
			s.sound(1, second)
			s.heard(lengths{1: 1100 * time.Millisecond})
		},
		"a call counts for one answer": func(s *scene) {
			s.user("弱雞說一下")
			s.quiet(900 * time.Millisecond)
			s.sound(1, second)
			s.claude("a")
			s.quiet(2 * second)
			s.user("好，謝謝")
			s.quiet(900 * time.Millisecond)
			s.sound(2, second)
			s.claude("b")
			s.heard(lengths{1: second}, "b")
		},
		"called while a dropped answer is still being spoken": func(s *scene) {
			s.user("大家覺得呢")
			s.quiet(900 * time.Millisecond)
			s.sound(1, 3*second)
			s.user("弱雞你覺得呢")
			s.sound(1, 200*time.Millisecond)
			s.claude("a")
			s.quiet(700 * time.Millisecond)
			s.sound(2, second)
			s.claude("b")
			s.heard(lengths{2: second}, "a")
		},
		"called right after a dropped answer, sound before the caption": func(s *scene) {
			s.user("大家覺得呢")
			s.sound(1, 2*second)
			s.quiet(600 * time.Millisecond)
			s.sound(2, 140*time.Millisecond)
			s.user("若金你覺得呢")
			s.sound(2, second)
			s.claude("a")
			s.claude("b")
			s.heard(lengths{2: 1140 * time.Millisecond}, "a")
		},
		"pauses inside a played answer": func(s *scene) {
			s.user("弱雞")
			s.sound(1, second)
			s.quiet(400 * time.Millisecond)
			s.sound(1, second)
			s.quiet(900 * time.Millisecond)
			s.sound(1, second)
			s.quiet(6 * second)
			s.sound(1, second)
			s.claude("a")
			s.heard(lengths{1: 4 * second})
		},
		"pauses inside a dropped answer": func(s *scene) {
			s.user("嗯")
			for range 5 {
				s.sound(1, 700*time.Millisecond)
				s.quiet(400 * time.Millisecond)
			}
			s.claude("a")
			s.heard(nil, "a")
		},
		"the caption of the call arrives while it is answered": func(s *scene) {
			s.user("弱雞")
			s.quiet(200 * time.Millisecond)
			s.sound(1, 100*time.Millisecond)
			s.user("弱雞你好")
			s.sound(1, second)
			s.quiet(3 * second)
			s.user("嗯")
			s.quiet(second)
			s.sound(2, second)
			s.heard(lengths{1: 1100 * time.Millisecond})
		},
		"off in the middle": func(s *scene) {
			s.user("弱雞")
			s.sound(1, second)
			s.v.set(SpeakOff, s.now)
			s.sound(2, second)
			s.v.set(SpeakCalled, s.now)
			s.sound(3, second)
			s.quiet(second)
			s.sound(4, second)
			s.heard(lengths{1: second})
		},
		"off while the sound is held": func(s *scene) {
			s.sound(1, 400*time.Millisecond)
			s.v.set(SpeakOff, s.now)
			s.user("弱雞")
			s.sound(1, second)
			s.claude("a")
			s.heard(nil, "a")
		},
		"free in the middle": func(s *scene) {
			s.user("嗯")
			s.sound(1, 2*second)
			s.v.set(SpeakFree, s.now)
			s.sound(2, second)
			s.quiet(second)
			s.sound(3, second)
			s.claude("a")
			s.heard(lengths{2: second, 3: second})
		},
		"called in the middle of a free answer": func(s *scene) {
			s.v.set(SpeakFree, s.now)
			s.sound(1, second)
			s.v.set(SpeakCalled, s.now)
			s.sound(1, second)
			s.quiet(second)
			s.user("嗯嗯")
			s.quiet(second)
			s.sound(2, second)
			s.heard(lengths{1: 2 * second})
		},
		"its caption comes before the sound": func(s *scene) {
			s.user("我說")
			s.claude("a")
			s.quiet(300 * time.Millisecond)
			s.sound(1, second)
			s.heard(nil, "a")
		},
	} {
		t.Run(name, func(t *testing.T) { play(newScene(t, SpeakCalled)) })
	}
}

func TestOffDropsAndFreePassesEverything(t *testing.T) {
	s := newScene(t, SpeakOff)
	s.user("弱雞")
	s.sound(1, second)
	s.claude("a")
	s.heard(nil, "a")
	s = newScene(t, SpeakFree)
	s.sound(1, second)
	if len(s.out) != 50 || len(s.v.held) > leadFrames {
		t.Errorf("free holds sound back: %d out, %d held", len(s.out), len(s.v.held))
	}
	s.claude("b")
	s.heard(lengths{1: second})
}

func TestTheConfirmationOfTheNameIsNeverHeard(t *testing.T) {
	for _, mode := range []string{SpeakOff, SpeakCalled, SpeakFree} {
		s := newScene(t, SpeakOff)
		s.v.fresh = true
		s.sound(1, second)
		s.v.set(mode, s.now)
		s.sound(1, second)
		s.quiet(second)
		s.sound(2, 300*time.Millisecond)
		s.user("弱雞，你好")
		s.quiet(second)
		s.sound(3, second)
		s.claude("answer")
		want := lengths{2: 300 * time.Millisecond, 3: second}
		if mode == SpeakOff {
			s.heard(nil, "answer")
			continue
		}
		s.heard(want)
	}
}

func TestTheHeldSoundStaysSmall(t *testing.T) {
	s := newScene(t, SpeakCalled)
	for range 200 {
		s.sound(1, 600*time.Millisecond)
		s.quiet(320 * time.Millisecond)
	}
	s.heard(nil)
	if len(s.v.held) != 0 || len(s.v.answers) > keptAnswers {
		t.Errorf("%d frames, %d answers", len(s.v.held), len(s.v.answers))
	}
}

func TestTheNameIsMatchedBySound(t *testing.T) {
	m := newNameMatcher("弱雞", nil)
	for _, text := range []string{"弱雞", "弱鸡你好", "請問洛基", "若基？", "诺基，", "若金", "若姬", "肉鸡，你好", "弱 雞", "若記得問弱雞", "若即若离，听得到吗？", "弱鸡是用客户有几个据点？", "这个我不确定。问问看若基。"} {
		if !m.in(text) {
			t.Errorf("missed %q", text)
		}
	}
	for _, text := range []string{"", "雞", "若即若離", "若即若离", "若即若离，", "他們若即若离，很奇怪", "若及時處理", "若基於這點", "若记得", "若继续", "弱機率", "弱幾率事件", "弱几率事件", "弱积分", "減弱機制", "薄弱机", "諾基亞", "诺基亚", "這個邏輯", "弱，雞", "若是", "雞肉機會", "豬肉急凍", "肌肉記憶", "ruo", "弱雞昨天說"} {
		if m.in(text) {
			t.Errorf("took %q", text)
		}
	}
}

func TestAnotherNameIsComparedAsText(t *testing.T) {
	for _, c := range []struct {
		name   string
		sounds []string
		text   string
		want   bool
	}{
		{"小克", nil, "嘿 小 克 你說", true},
		{"小克", nil, "弱雞", false},
		{"Mo", nil, "hey MO, tell me", true},
		{"Mo", nil, "請mo說", true},
		{"Mo", nil, "a moment, Momo", false},
		{"Old Joe", nil, "ask old  joe", true},
		{"小雞", []string{"ruo ji/jin"}, "若金", true},
		{"小雞", []string{"ruo ji/jin"}, "洛基", false},
		{"小雞", []string{"xiao ji", "ji", ""}, "機", false},
		{"小雞", []string{"xiao ji"}, "小雞", true},
	} {
		if got := newNameMatcher(c.name, c.sounds).in(c.text); got != c.want {
			t.Errorf("%s %v in %q: %v", c.name, c.sounds, c.text, got)
		}
	}
}

func TestNoCharacterHasTwoReadings(t *testing.T) {
	seen := map[rune]bool{}
	for _, r := range "若弱雞鸡基金諾诺洛" {
		seen[r] = readings[r] != ""
		if !seen[r] {
			t.Errorf("%c has no reading", r)
		}
	}
}

func TestTheServiceJudgesClaudesSound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		if v := s.Current(); v.Name != "弱雞" || v.Speak != SpeakOff {
			t.Fatal(v)
		}
		say := func(mark byte, n int) (heard int) {
			for range n {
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
		if _, err := s.press(true, SpeakCalled); err != nil || f.gates != [2]bool{true, true} {
			t.Fatal(err)
		}
		f.captions <- Caption{Who: "user", Text: "先看這裡"}
		if n := say(1, 60) + say(0, 50); n != 0 {
			t.Fatalf("%d frames of an uncalled answer", n)
		}
		f.captions <- Caption{Who: "claude", Text: "first"}
		f.captions <- Caption{Who: "user", Text: "弱雞你說"}
		if n := say(0, 10) + say(2, 50) + say(0, 60); n != 50 {
			t.Fatalf("%d of 50 frames", n)
		}
		f.captions <- Caption{Who: "claude", Text: "second"}
		synctest.Wait()
		got := s.Captions(0)
		if len(got) != 4 || !got[1].Unheard || got[3].Unheard || got[3].Text != "second" {
			t.Fatal(got)
		}
		if all := strings.Join(f.events, "\n"); !strings.Contains(all, `"unheard":true`) {
			t.Fatal(all)
		}
		f.captions <- Caption{Who: "user", Text: "弱雞"}
		say(3, 10)
		if _, err := s.press(true, SpeakOff); err != nil || say(3, 10) != 0 {
			t.Fatal("off did not stop the sound", err)
		}
		f.captions <- Caption{Who: "claude", Text: "cut"}
		say(0, 40)
		if got := s.Captions(0); got[len(got)-1].Text != "cut" || got[len(got)-1].Unheard {
			t.Fatal(got)
		}
		if _, err := s.press(true, SpeakCalled); err != nil {
			t.Fatal(err)
		}
		f.captions <- Caption{Who: "user", Text: "弱雞"}
		f.count.Store(3)
		f.changes <- f.State()
		synctest.Wait()
		if say(4, 60) == 0 {
			t.Fatal("called answer cut when someone joined")
		}
		f.captions <- Caption{Who: "claude", Text: "last"}
		synctest.Wait()
		s.Leave()
		synctest.Wait()
		if got := s.Captions(0); got[len(got)-1].Text != "last" || got[len(got)-1].Unheard {
			t.Fatal(got)
		}
	})
}

func (s *scene) take() {
	for _, c := range s.v.judged(s.now, false) {
		s.seen = append(s.seen, c.Caption)
		s.records = append(s.records, c.answer)
	}
}
