//go:build unix

package meetingguest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTheFirstPartEndsAtAParagraph(t *testing.T) {
	zh := func(n int) string { return strings.Repeat("字", n) }
	for name, c := range map[string]struct {
		text string
		want int
	}{
		"fits":                        {zh(1600), 1600},
		"English fits":                {strings.Repeat("word ", 640), 3200},
		"paragraph":                   {zh(700) + "\n\n" + zh(500) + "\n\n" + zh(300) + "\n" + zh(9000), 1202},
		"paragraph ends at the limit": {zh(1599) + "\n\n" + zh(9), 1599},
		"only an early paragraph":     {zh(100) + "\n\n" + zh(1300) + "\n" + zh(9000), 1402},
		"no break at all":             {zh(9000), 1600},
		"English":                     {strings.Repeat("a", 3000) + "\n\n" + strings.Repeat("a", 3000), 3000},
	} {
		if got := utf8.RuneCountInString(c.text[:firstPart(c.text)]); got != c.want {
			t.Errorf("%s: %d characters, not %d", name, got, c.want)
		}
	}
}

func TestOnlyALongBriefingHasMoreNotes(t *testing.T) {
	o, err := newOpening("弱雞", "Tessaro.\nMORE NOTES\nend")
	if err != nil || o.file != o.first || strings.Contains(o.file, moreNotes) || o.prompt != repeatAll || !strings.Contains(o.file, notInNotes) {
		t.Errorf("%+v %v", o, err)
	}
	head, tail := strings.Repeat("甲", 1500), strings.Repeat("乙", 14000)
	o, err = newOpening("弱雞", head+"\n\n"+tail)
	if err != nil || o.prompt != repeatFirst || !strings.Contains(o.first, notInFirstPart) {
		t.Errorf("%q %v", o.prompt, err)
	}
	first, rest, found := strings.Cut(o.file, "\n"+moreNotes+"\n")
	if !found || strings.TrimSpace(first) != o.first || !strings.HasSuffix(first, head+"\n") || rest != tail {
		t.Error("the parts are not the briefing")
	}
}

func TestAGuestThatDidNotReadItsBriefingIsClosed(t *testing.T) {
	h := newFakeHost(t)
	s := newService(t, h)
	long := strings.Repeat("甲", 1500) + "\n\n" + strings.Repeat("乙", 3000)
	g, err := s.Start(context.Background(), Params{Host: "mac", Briefing: long})
	if err != nil {
		t.Fatal(err)
	}
	if got := args(h.get("guest.args")); got[len(got)-1] != repeatFirst || !strings.HasSuffix(h.get("guest.in"), "乙") {
		t.Errorf("prompt %q", got[len(got)-1])
	}
	g.Close()
	h.put("unread", "")
	if _, err := s.Start(context.Background(), Params{Host: "mac", Briefing: long}); codeOf(err) != CodeStart {
		t.Error(err)
	}
	if left := h.left(); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
}

func TestTheCleanUpCountsOnlyWhenNothingOfTheGuestIsLeft(t *testing.T) {
	for _, what := range []string{"the guest's folder", "the briefing", "the transcript"} {
		t.Run(what, func(t *testing.T) {
			h := newFakeHost(t)
			s := newService(t, h)
			g := startGuest(t, h, s)
			at := map[string]string{
				"the guest's folder": g.rec.Dir, "the briefing": g.rec.folder(), "the transcript": filepath.Dir(g.transcript),
			}[what]
			if err := os.WriteFile(filepath.Join(at, briefingFile), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(at, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(at, 0o700) })
			if s.finish(g.rec) {
				t.Error("counted as done")
			}
			if _, err := os.Stat(s.path()); err != nil {
				t.Errorf("the record is gone: %v", err)
			}
			if err := os.Chmod(at, 0o700); err != nil {
				t.Fatal(err)
			}
			next := &Service{Dir: s.Dir, Host: h, NewID: s.NewID, Timing: s.Timing}
			if !next.Recover(context.Background()) || len(h.left()) != 0 {
				t.Errorf("the next try left %q", h.left())
			}
			if _, err := os.Stat(s.path()); !os.IsNotExist(err) {
				t.Errorf("the record stays: %v", err)
			}
		})
	}
}

func TestWhatNeverExistedIsCleanedUp(t *testing.T) {
	h := newFakeHost(t)
	s := newService(t, h)
	session, err := newSession()
	if err != nil {
		t.Fatal(err)
	}
	rec := &record{Host: "mac", Dir: filepath.Join(h.home, ".config/agents-manager", folderName, "g.AAAAAAAA"), Session: session}
	if err := s.write(rec); err != nil {
		t.Fatal(err)
	}
	if !s.finish(rec) {
		t.Error("nothing was there, but the clean-up failed")
	}
	if _, err := os.Stat(s.path()); !os.IsNotExist(err) {
		t.Errorf("the record stays: %v", err)
	}
}
