package meeting

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestDeliveryNeedsHalfASecondMissing(t *testing.T) {
	for _, c := range []struct {
		in, out int
		want    string
	}{{100, 100, "played"}, {100, 76, "played"}, {100, 75, "partly"}, {100, 0, "dropped"}, {4, 0, ""}} {
		a := &answer{inFrames: c.in, outFrames: c.out, disposition: disposition(c.in, c.out), reason: whyCalled}
		if got, _ := a.delivery(); got != c.want {
			t.Errorf("%d of %d: %q, want %q", c.out, c.in, got, c.want)
		}
	}
	var none *answer
	if got, _ := none.delivery(); got != "" {
		t.Error("guessed", got)
	}
}

func TestTwoStretchesAndTwoCaptionsOfOneAnswer(t *testing.T) {
	s := newScene(t, SpeakCalled)
	s.user("弱雞")
	s.sound(1, second)
	s.claude("a")
	s.sound(1, 200*time.Millisecond)
	s.claude("b")
	s.quiet(2 * second)
	s.sound(1, second)
	s.quiet(3 * second)
	if len(s.records) != 2 || s.records[0] == nil || s.records[0] != s.records[1] {
		t.Fatal(s.records)
	}
	if a := s.records[0]; a.inFrames != 110 || a.outFrames != 110 {
		t.Fatalf("%+v", a)
	}
}

func (s *Service) heardCaption(t *testing.T, text string) Caption {
	t.Helper()
	for _, c := range s.Captions(0) {
		if c.Text == text {
			return c
		}
	}
	t.Fatal("no caption", text)
	return Caption{}
}

func feed(f *fake, mark byte, n int) {
	for range n {
		time.Sleep(20 * time.Millisecond)
		in := Frame{}
		if mark != 0 {
			in[0], in[1] = mark, 1
		}
		f.call.in <- in
		<-f.out
		synctest.Wait()
	}
}

func TestACaptionIsMarkedAgainWhenItsRecordFills(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		s.awake()
		if _, err := s.press(true, SpeakCalled); err != nil {
			t.Fatal(err)
		}
		feed(f, 1, 90)
		f.captions <- Caption{Who: "claude", Text: "uncalled"}
		synctest.Wait()
		before := s.heardCaption(t, "uncalled")
		if before.Delivery != "" || !before.Unheard {
			t.Fatal("filled before the sound ended", before)
		}
		feed(f, 0, 70)
		after := s.heardCaption(t, "uncalled")
		if after.Seq != before.Seq || after.Delivery != answerDropped || after.DeliveryReason != whyUncalled {
			t.Fatal(after)
		}
		if got := s.Captions(before.Seq - 1); got[0].Delivery != answerDropped {
			t.Fatal("a page that reconnects misses it", got)
		}
		if last := strings.Join(f.events, "\n"); strings.Count(last, `"text":"uncalled"`) != 2 {
			t.Fatal("not published again", last)
		}
		s.Leave()
		synctest.Wait()
	})
}

func TestLeavingWhileASoundDrainsStillMarksItsCaption(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		s.awake()
		if _, err := s.press(true, SpeakCalled); err != nil {
			t.Fatal(err)
		}
		f.captions <- Caption{Who: "user", Text: "弱雞"}
		feed(f, 1, 40)
		f.captions <- Caption{Who: "claude", Text: "cut"}
		synctest.Wait()
		feed(f, 1, 40)
		s.Leave()
		synctest.Wait()
		if got := s.heardCaption(t, "cut"); got.Delivery == "" || got.Unheard {
			t.Fatal(got)
		}
	})
}
