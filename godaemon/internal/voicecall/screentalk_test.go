package voicecall

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

type talkRig struct {
	t *testing.T
	b *fakeBots
	s *Service
	c *Call
	l *Link
}

func talkCall(t *testing.T, page string, unreadable int, m MeetingCall) *talkRig {
	t.Helper()
	b := newBots()
	b.page = page
	for range unreadable {
		b.reads = append(b.reads, "")
	}
	s, _ := newService(b)
	slot, _ := s.ReserveMeeting()
	c, l, no := slot.Start(t.Context(), "b1", m)
	if no != nil {
		t.Fatal(no)
	}
	t.Cleanup(func() { c.End(EndHangup, ""); <-c.done; slot.Release() })
	for ready := false; !ready; {
		select {
		case e := <-l.Events:
			if said, ok := e.(Said); ok {
				t.Errorf("heard before anything was said: %+v", said)
			}
			ready = e == Notice{Type: "notice", Code: NoticeReady}
		case <-l.Closed:
			t.Fatalf("ended: %+v", l.Final())
		}
	}
	return &talkRig{t: t, b: b, s: s, c: c, l: l}
}

func (r *talkRig) said() (out []string) {
	r.t.Helper()
	for limit := time.After(60 * time.Millisecond); ; {
		select {
		case e := <-r.l.Events:
			if v, ok := e.(Said); ok {
				mark := ""
				if v.Intro {
					mark = " (intro)"
				}
				if v.Echo {
					mark += " (echo)"
				}
				out = append(out, v.Who[:1]+":"+v.Text+mark)
			}
		case <-r.l.Closed:
			r.t.Fatalf("ended: %+v", r.l.Final())
		case <-limit:
			return out
		}
	}
}

func (r *talkRig) show(step, page string, want ...string) {
	r.t.Helper()
	r.b.set(func(b *fakeBots) { b.page = page })
	if got := r.said(); !slices.Equal(got, want) {
		r.t.Errorf("%s: %q, want %q", step, got, want)
	}
}

func work(from, to int) string {
	var b strings.Builder
	for i := from; i <= to; i++ {
		fmt.Fprintf(&b, "● Step %d\n  ⎿  Done\n\n", i)
	}
	return b.String()
}

const (
	name  = "User (voice): 弱雞\n\n"
	leave = "User (voice): 弱雞，離開會議\n\n"
	fine  = "Claude (voice): 好的。\n\n"
)

func TestASentenceSaidAgainOrContinuedIsHeard(t *testing.T) {
	r := talkCall(t, work(1, 5), 0, MeetingCall{})
	r.show("first", work(1, 5)+name, "u:弱雞")
	r.show("still there", work(2, 5)+name+work(6, 8))
	r.show("scrolled off", work(20, 60))
	r.show("continued", work(22, 60)+leave, "u:弱雞，離開會議")
	r.show("scrolled off again", work(40, 80))
	r.show("said again", work(41, 80)+leave, "u:弱雞，離開會議")
	r.show("twice in a row", work(43, 80)+leave+leave, "u:弱雞，離開會議")
	r.show("answered", work(44, 80)+leave+leave+fine, "c:好的。")
	r.show("the same exchange", work(48, 80)+leave+leave+fine+leave+fine, "u:弱雞，離開會議", "c:好的。")
	r.show("off and on in one read", work(50, 80)+work(90, 99), []string(nil)...)
	r.show("with a spinner below", work(52, 80)+work(90, 99)+leave+"✻ Pondering… (3s · ↑ 20 tokens)\n", "u:弱雞，離開會議")
	r.show("while a tool runs", work(60, 80)+work(90, 99)+leave+"● Bash(sleep 9)\n  ⎿  Running…\n")
	r.show("above the running tool", work(61, 80)+work(90, 99)+leave+name+"● Bash(sleep 9)\n  ⎿  Running…\n", "u:弱雞")
}

func TestAScrolledOffLineIsHeardAgainInTheSameRead(t *testing.T) {
	r := talkCall(t, "", 0, MeetingCall{})
	r.show("first", leave+work(1, 20), "u:弱雞，離開會議")
	r.show("the old one off, the new one on", work(2, 20)+leave, "u:弱雞，離開會議")
}

func TestAnOldLineThatIsDrawnAgainIsNotHeardAgain(t *testing.T) {
	const before = "● 昨天\n\n"
	r := talkCall(t, work(1, 3), 0, MeetingCall{})
	all := work(1, 3) + name + fine + work(4, 6) + leave + work(7, 40)
	r.show("first", work(1, 3)+name+fine+work(4, 6)+leave, "u:弱雞", "c:好的。", "u:弱雞，離開會議")
	r.show("scrolled off", work(10, 40))
	r.show("a taller window", all)
	r.show("scrolled off", work(10, 40))
	r.show("blank", "")
	r.show("drawn again", all)
	r.show("a list in its place", "  Pick one\n  a\n  b\n  Esc to close\n")
	r.show("back from the list", all)
	r.show("scrolled off", work(20, 40))
	r.show("scrolled up by hand", work(2, 3)+name+fine+work(4, 6)+leave+work(7, 9))
	r.show("back at the end", work(20, 40))
	r.show("a wider window with the first lines", before+all)
	r.show("the last line at the bottom", work(1, 3)+name+fine+work(4, 6)+leave)
	r.show("a list right after a line", "  Pick one\n  a\n  b\n  Esc to close\n")
	r.show("back", work(1, 3)+name+fine+work(4, 6)+leave)
	r.show("new", work(1, 3)+name+fine+work(4, 6)+leave+name, "u:弱雞")
}

func TestLinesFromBeforeTheCallStayOldWhenTheFirstReadFails(t *testing.T) {
	r := talkCall(t, leave+work(1, 3), 1, MeetingCall{})
	r.show("old", leave+work(1, 3))
	r.show("new", leave+work(1, 3)+leave, "u:弱雞，離開會議")
}

func TestTheIntroductionIsKnownByItsWords(t *testing.T) {
	loud := make([]byte, FrameBytes)
	intro := MeetingCall{Name: "弱雞", Intro: func() [][]byte { return [][]byte{loud} }}
	const (
		first  = "User (voice): 在这场会议里，\n\n"
		second = "User (voice): 你的名字是洛基。\n\n"
		whole  = "User (voice): 在这场会议里，你的名字是若姬。\n\n"
	)
	t.Run("a caption before it", func(t *testing.T) {
		t.Parallel()
		r := talkCall(t, "", 0, intro)
		r.show("leave", leave, "u:弱雞，離開會議")
		r.show("intro", leave+whole, "u:在这场会议里，你的名字是若姬。 (intro)")
	})
	t.Run("late", func(t *testing.T) {
		t.Parallel()
		r := talkCall(t, "", 0, intro)
		time.Sleep(3200 * time.Millisecond)
		r.show("intro", whole, "u:在这场会议里，你的名字是若姬。 (intro)")
	})
	t.Run("with other talk glued on", func(t *testing.T) {
		t.Parallel()
		r := talkCall(t, "", 0, intro)
		r.show("intro", "User (voice): 好在这场会议里，你的名字是若姬。我们开始吧\n\n", "u:好在这场会议里，你的名字是若姬。我们开始吧 (echo)")
		r.show("a question about it", "User (voice): 好在这场会议里，你的名字是若姬。我们开始吧\n\nUser (voice): 弱鸡你的名字是什么\n\n", "u:弱鸡你的名字是什么")
	})
	t.Run("in two parts", func(t *testing.T) {
		t.Parallel()
		r := talkCall(t, "", 0, intro)
		r.show("intro", first+second, "u:在这场会议里，", "u:你的名字是洛基。 (echo)")
	})
}

func TestSpokenLinesAreReadFromTheScreen(t *testing.T) {
	const page = "● 回覆 User (voice): 不是\n  User (voice): 也不是\n\nUser (voice): 弱鸡，\n请离开会议。\n\nClaude (voice): Good\nbye.\n\n✻ Thinking…\n────\n❯ User (voice): x\n────\n  ✔ Call · listening\n"
	got := readTalk(page)
	var rows []Said
	for _, r := range got.rows {
		rows = append(rows, r.Said)
	}
	want := []Said{{Text: "● 回覆 User (voice): 不是"}, {Text: "User (voice): 也不是"}, {Who: WhoUser, Text: "弱鸡，请离开会议。"}, {Who: WhoClaude, Text: "Good bye."}}
	if !got.live || !slices.Equal(rows, want) {
		t.Fatalf("%+v", got)
	}
}
