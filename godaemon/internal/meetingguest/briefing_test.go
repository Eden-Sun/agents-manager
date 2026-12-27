//go:build unix

package meetingguest

import (
	"context"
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
