package voicecall

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

type phoneRig struct {
	t *testing.T
	b *fakeBots
	s *Service
	c *Call
	l *Link
}

func phoneCall(t *testing.T, page string) *phoneRig {
	t.Helper()
	b := newBots()
	b.page = page
	s, _, c, l := begin(t, b)
	s.Timing.Hold = 5 * time.Second
	t.Cleanup(func() { c.End(EndHangup, ""); <-c.done })
	return &phoneRig{t: t, b: b, s: s, c: c, l: l}
}

func (r *phoneRig) show(step, page string, want ...string) {
	r.t.Helper()
	r.b.set(func(b *fakeBots) { b.page = page })
	var got []string
	for limit := time.After(60 * time.Millisecond); ; {
		select {
		case e := <-r.l.Events:
			if v, ok := e.(Caption); ok {
				if v.CallID != r.c.ID || v.Type != "said" || v.After > v.At {
					r.t.Errorf("%s: %+v", step, v)
				}
				got = append(got, fmt.Sprintf("%d%s:%s", v.Seq, v.Who[:1], v.Text))
			}
			if v, ok := e.(Said); ok {
				r.t.Errorf("%s: a meeting event on a phone call: %+v", step, v)
			}
			continue
		case <-limit:
		}
		break
	}
	if !slices.Equal(got, want) {
		r.t.Errorf("%s: %q, want %q", step, got, want)
	}
}

func TestAPhoneCallShowsWhatIsOnTheScreen(t *testing.T) {
	old := leave + work(1, 3)
	r := phoneCall(t, old)
	r.show("from before the call", old)
	r.show("idle", old+name, "1u:弱雞")
	r.show("still there", old+name)
	busy := "● Bash(sleep 9)\n  ⎿  Running…\n\n"
	r.show("in a working turn", old+name+busy+fine+"✻ Pondering… (3s)\n", "2c:好的。")
	r.show("grows", old+name+busy+"Claude (voice): 好的。我先看\n\n", "2c:好的。我先看")
	all := old + name + busy + "Claude (voice): 好的。我先看\n\n" + work(4, 9)
	r.show("more work", all)
	r.show("blank", "")
	r.show("drawn again", all)
	r.show("scrolled off", work(7, 40))
	r.show("a taller window", all+work(10, 40))
	r.show("said again", all+work(10, 40)+name, "3u:弱雞")
}

func TestLinesThatComeBackIntoViewAreNotLive(t *testing.T) {
	const before = "User (voice): 上一通說的話\n\nClaude (voice): 上一通的回答。\n\n"
	t.Run("before anything is said", func(t *testing.T) {
		r := phoneCall(t, work(5, 12))
		r.show("a taller window", before+work(3, 12))
		r.show("still there", before+work(3, 12))
		r.show("new", before+work(3, 12)+name, "1u:弱雞")
	})
	t.Run("after a line", func(t *testing.T) {
		r := phoneCall(t, work(5, 12))
		r.show("new", work(5, 12)+name, "1u:弱雞")
		r.show("a taller window", before+work(1, 12)+name)
		r.show("back and answered", work(5, 12)+name+fine, "2c:好的。")
	})
	t.Run("older than the lines that are remembered", func(t *testing.T) {
		r := phoneCall(t, "")
		first, page := "User (voice): 第一句\n\n", ""
		r.show("first", first+work(1, 3), "1u:第一句")
		for i := range keptEntries + 5 {
			line := fmt.Sprintf("User (voice): 後來的第 %d 句。\n\n", i)
			page += line
			r.show(line, work(3, 3)+page, fmt.Sprintf("%du:後來的第 %d 句。", i+2, i))
		}
		r.show("scrolled up", first+work(1, 3)+page)
	})
}

func TestTheTopLineOfTheScreenStillGrows(t *testing.T) {
	r := phoneCall(t, "")
	r.show("first", fine+work(1, 3), "1c:好的。")
	r.show("grown", "Claude (voice): 好的。我先看\n\n"+work(1, 3), "1c:好的。我先看")
}

func TestHoldStopsTheLiveCaptionsAndTheReturnCatchesUp(t *testing.T) {
	r := phoneCall(t, "")
	r.show("before", name, "1u:弱雞")
	r.c.Hold(r.l)
	r.show("held", name+fine)
	r.c.mu.Lock()
	read := r.c.talk.read
	r.c.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	r.c.mu.Lock()
	still := r.c.talk.read.Equal(read)
	r.c.mu.Unlock()
	if !still {
		t.Error("the captions were read while the call was held")
	}
	_, l, no := r.s.Resume("b1", r.c.ID, false)
	if no != nil {
		t.Fatal(no)
	}
	r.l = l
	r.show("back", name+fine, "2c:好的。")
}

func TestHangUpStopsTheLiveCaptions(t *testing.T) {
	r := phoneCall(t, "")
	r.show("before", name, "1u:弱雞")
	r.c.End(EndHangup, "")
	r.c.caption(name+fine+"────\n❯ \n", time.Now())
	<-r.c.done
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	if r.c.talk.seq != 1 {
		t.Error("a caption was taken after the hang-up")
	}
}

func TestLiveCaptionsNeverCutTheCallAndAreNotLogged(t *testing.T) {
	var log strings.Builder
	was := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(was)
	l := &Link{Events: make(chan any, 32), Closed: make(chan struct{})}
	c := &Call{ID: "c1", link: l, mic: newRing(), speaker: newRing(), s: &Service{}}
	c.talk.skip("● Hi\n", time.Now())
	page := "● Hi\n\n"
	for i := range 50 {
		page += fmt.Sprintf("User (voice): secret %d.\n\n", i)
	}
	var seqs []uint64
	for range 5 {
		c.caption(page, time.Now())
		if c.link != l {
			t.Fatal("captions cut the phone off")
		}
		for len(l.Events) > 0 {
			seqs = append(seqs, (<-l.Events).(Caption).Seq)
		}
	}
	if len(seqs) != 50 || !slices.IsSorted(seqs) || seqs[49] != 50 {
		t.Fatalf("%v", seqs)
	}
	if log.Len() > 0 {
		t.Fatalf("logged: %s", log.String())
	}
}

func TestACaptionOnTheWire(t *testing.T) {
	at := time.Date(2027, 1, 1, 1, 2, 3, 0, time.UTC)
	raw, _ := json.Marshal(Caption{Type: "said", CallID: "c1", Seq: 4, Who: WhoUser, Text: "嗨", After: holdStamp(at), At: holdStamp(at.Add(400 * time.Millisecond))})
	if got, want := string(raw), `{"type":"said","call_id":"c1","seq":4,"who":"user","text":"嗨","after":"2027-01-01T01:02:03.000Z","at":"2027-01-01T01:02:03.400Z"}`; got != want {
		t.Fatal(got)
	}
}

func TestAMeetingGetsNoPhoneCaptions(t *testing.T) {
	r := talkCall(t, "", 0, MeetingCall{})
	r.b.set(func(b *fakeBots) { b.page = name })
	for limit := time.After(80 * time.Millisecond); ; {
		select {
		case e := <-r.l.Events:
			if v, ok := e.(Caption); ok {
				t.Fatalf("%+v", v)
			}
			continue
		case <-limit:
		}
		break
	}
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	if r.c.talk.seq != 0 || r.c.talk.heard.begun {
		t.Fatal("the phone caption reader ran in a meeting")
	}
}
