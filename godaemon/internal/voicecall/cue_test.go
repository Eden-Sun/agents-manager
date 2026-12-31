package voicecall

import (
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

type cueDevice struct {
	Device
	written [][]byte
	tick    func(n int)
}

func (d *cueDevice) Done() <-chan struct{} { return nil }
func (d *cueDevice) WriteMic(f []byte) error {
	d.written = append(d.written, slices.Clone(f))
	d.tick(len(d.written))
	return nil
}

func pcm(level byte, tag byte) []byte {
	f := make([]byte, FrameBytes)
	f[0], f[1] = level, tag
	return f
}

type cueTalk struct {
	Talk
	mu  sync.Mutex
	cut []bool
}

func (t *cueTalk) Cued(_, _ string, _, _ time.Time, cut int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cut = append(t.cut, cut > 0)
}

func (t *cueTalk) got(c *Call) []bool {
	c.notes.flush()
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.cut)
}

func cueCall(talk *cueTalk) *Call {
	return &Call{s: &Service{Talk: talk}, meeting: &MeetingCall{Name: "x"}, mic: newRing(), endc: make(chan ending, 1)}
}

func sentence(n int) (out [][]byte) {
	for i := range n {
		out = append(out, pcm(200, byte(i+1)))
	}
	return out
}

func TestParticipantsAreNeverLostUnderTheCue(t *testing.T) {
	const cueFrames, spoken = 20, 8
	for name, start := range map[string]int{"first frame": 0, "middle": cueFrames / 2, "last frame": cueFrames - 1} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				talk := &cueTalk{}
				c := cueCall(talk)
				done, ok := c.Cue(introline.Sharing, sentence(cueFrames))
				if !ok {
					t.Fatal("refused")
				}
				var sent [][]byte
				mic := func(n int) {
					if n >= start && n < start+spoken {
						f := pcm(100, byte(100+n))
						f[3] = 1
						sent = append(sent, f)
						c.mic.push(f)
					} else if n < start {
						c.mic.push(make([]byte, FrameBytes))
					}
				}
				mic(0)
				d := &cueDevice{tick: func(n int) { mic(n) }}
				ctx := t.Context()
				go c.pumpMic(ctx, d)
				time.Sleep(time.Duration(cueFrames+spoken+4) * frameTime)
				synctest.Wait()
				var cued, people [][]byte
				for _, f := range d.written {
					switch {
					case f[0] == 200:
						cued = append(cued, f)
					case f[0] == 100:
						people = append(people, f)
					}
				}
				if !slices.EqualFunc(people, sent, slices.Equal) {
					t.Fatalf("heard %d of %d frames", len(people), len(sent))
				}
				if len(cued) != start || !slices.EqualFunc(d.written[start:start+spoken], sent, slices.Equal) {
					t.Fatalf("%d cue frames before the speech of frame %d", len(cued), start)
				}
				want, cut := CueInterrupted, []bool{true}
				if start == 0 {
					want, cut = CueCancelled, nil
				}
				if got := <-done; got != want || !slices.Equal(talk.got(c), cut) {
					t.Fatal(got, talk.got(c))
				}
			})
		})
	}
}

func TestAQueueOfSilenceAndSpeechKeepsTheSpeech(t *testing.T) {
	c := cueCall(&cueTalk{})
	c.Cue(introline.Sharing, sentence(5))
	c.mic.push(make([]byte, FrameBytes))
	c.mic.push(pcm(100, 1))
	c.mic.push(pcm(100, 2))
	got, ok := c.cueFrame()
	next, more := c.mic.pop()
	if !ok || got[1] != 1 || !more || next[1] != 2 {
		t.Fatal(got[:2], ok, more)
	}
}

func TestTheCueIsPlayedWholeAndRecognisedOnce(t *testing.T) {
	talk := &cueTalk{}
	c := cueCall(talk)
	done, _ := c.Cue(introline.Sharing, sentence(3))
	if _, ok := c.Cue(introline.Sharing, sentence(1)); ok {
		t.Fatal("two at once")
	}
	for i := range 3 {
		if f, ok := c.cueFrame(); !ok || f[1] != byte(i+1) {
			t.Fatal(i)
		}
	}
	if <-done != CuePlayed || !slices.Equal(talk.got(c), []bool{false}) {
		t.Fatal(talk.got(c))
	}
	if c.takeCueLocked("你的投") || c.takeCueLocked("你的投影片已经停止分享") || c.takeCueLocked("你的投影片已经开始分享吗") || !c.takeCueLocked("你的投影片已经开始分享") || c.takeCueLocked(introline.Sharing) {
		t.Fatal("recognition")
	}
}

func TestACutCueIsRecognisedByWhatWasPlayedOfIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cueCall(&cueTalk{})
		cut := func(frames int) {
			c.Cue(introline.Sharing, sentence(125))
			for range frames {
				c.cueFrame()
			}
			c.mic.push(pcm(100, 1))
			c.cueFrame()
		}
		cut(15)
		if c.takeCueLocked("你") || c.takeCueLocked("大家") || c.takeCueLocked("你的投影片已經") || !c.takeCueLocked("你的") {
			t.Fatal("after 0.3 s")
		}
		cut(65)
		c.Cue(introline.Sharing, sentence(125))
		if !c.takeCueLocked("你的投影片已") {
			t.Fatal("a fragment written after the replay started")
		}
		c.mu.Lock()
		c.endCueLocked(CueCancelled)
		c.mu.Unlock()
		cut(15)
		time.Sleep(introline.CutLate)
		if c.takeCueLocked("你的") {
			t.Fatal("after its window")
		}
	})
}

type heldTalk struct {
	cueTalk
	hold, repeated chan struct{}
}

func (t *heldTalk) Cued(string, string, time.Time, time.Time, int) { <-t.hold }
func (t *heldTalk) Repeated(string, time.Time, time.Time)          { <-t.hold; close(t.repeated) }

func TestTheMicrophoneNeverWaitsForTheRecorder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		talk := &heldTalk{hold: make(chan struct{}), repeated: make(chan struct{})}
		c := cueCall(&cueTalk{})
		c.s.Talk = talk
		c.Cue(introline.Sharing, sentence(2))
		c.cueFrame()
		c.cueFrame()
		done, _ := c.Repeat(sentence(1))
		c.introFrame()
		<-done
		if !c.mu.TryLock() {
			t.Fatal("held")
		}
		c.mu.Unlock()
		close(talk.hold)
		<-talk.repeated
	})
}

func TestACutSentenceNeverTakesTheWholeOne(t *testing.T) {
	c := cueCall(&cueTalk{})
	c.Cue(introline.Sharing, sentence(20))
	for range 19 {
		c.cueFrame()
	}
	c.mic.push(pcm(100, 1))
	c.cueFrame()
	if c.takeCueLocked(introline.Sharing) || !c.takeCueLocked("你的投影片已经开始分") {
		t.Fatal("recognition")
	}
}

func TestWhatEndsTheCue(t *testing.T) {
	for name, end := range map[string]func(*Call){
		"listening off":  func(c *Call) { c.Listen(false) },
		"the repeat cue": func(c *Call) { c.Repeat(sentence(2)) },
		"a redial":       func(c *Call) { c.setRedialling(true, NoticeRedial) },
	} {
		c := cueCall(&cueTalk{})
		c.speaker = newRing()
		done, _ := c.Cue(introline.Sharing, sentence(9))
		end(c)
		select {
		case played := <-done:
			if played != CueCancelled {
				t.Error(name)
			}
		default:
			t.Error(name, "still playing")
		}
		if _, ok := c.cueFrame(); ok {
			t.Error(name, "frames left")
		}
	}
	for name, block := range map[string]func(*Call){
		"not listening": func(c *Call) { c.Listen(false) },
		"the intro":     func(c *Call) { c.intro = sentence(1) },
		"redialling":    func(c *Call) { c.redialling = true },
	} {
		c := cueCall(&cueTalk{})
		block(c)
		if _, ok := c.Cue(introline.Sharing, sentence(1)); ok {
			t.Error(name)
		}
	}
}
