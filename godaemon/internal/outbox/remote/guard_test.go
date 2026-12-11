package remote

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
)

func TestARemoteHomeWithADotComponentIsRefused(t *testing.T) {
	for _, home := range []string{"/Users/./m", "/Users/m/.", "/Users/../m"} {
		if d, ok := RemoteDir(home, "", false, "01ABC"); ok {
			t.Fatalf("%q accepted as %q", home, d)
		}
	}
}

func TestAgyImageFilesAreNeverListedFromTheRemoteOutbox(t *testing.T) {
	sha := strings.Repeat("a", 64)
	out := "AM_OUTBOX_OK\n1 10\t00\tagy-images/" + sha + ".png\n1 10\t00\tagy-images/" + sha[:63] + ".png\n1 10\t00\tagy-images/" + sha + ".bmp\nAM_OUTBOX_DONE\n"
	files, ok := ParseList(out, 0)
	if !ok || strings.Join(names(files), ",") != "agy-images/"+sha[:63]+".png,agy-images/"+sha+".bmp" {
		t.Fatalf("%v", names(files))
	}
}

func TestTheRemoteListingIsCappedAtMaxEntriesNewestFirst(t *testing.T) {
	var b strings.Builder
	b.WriteString("AM_OUTBOX_OK\n")
	for i := 0; i < outbox.MaxEntries+5; i++ {
		fmt.Fprintf(&b, "1 %d\t00\tf%04d.txt\n", 1000+i, i)
	}
	b.WriteString("AM_OUTBOX_DONE\n")
	files, ok := ParseList(b.String(), 0)
	if !ok || len(files) != outbox.MaxEntries || files[0].Name != fmt.Sprintf("f%04d.txt", outbox.MaxEntries+4) {
		t.Fatalf("%d %v", len(files), files[0])
	}
}

func TestTheOpeningHeaderLineIsCappedEvenWhenItEnds(t *testing.T) {
	if _, err := ReadOpening(bufioOf([]byte("AM_OUTBOX_MISSING" + strings.Repeat(" ", 60) + "\n"))); err == nil {
		t.Fatal("a 77-byte header line was accepted")
	}
	if o, err := ReadOpening(bufioOf([]byte("AM_OUTBOX_MISSING" + strings.Repeat(" ", 40) + "\n"))); err != nil || o.Kind != OpeningMissing {
		t.Fatal("a trailing-space header under the cap must still parse", err)
	}
}

func TestAnAnnouncedLengthOverTheCapIsRefusedEvenWithBytesBehindIt(t *testing.T) {
	b := append([]byte(fmt.Sprintf("AM_OUTBOX_FILE %d\n", outbox.MaxBytes+1)), make([]byte, 64)...)
	if _, err := ReadOpening(bufioOf(b)); err == nil {
		t.Fatal("over-cap length accepted")
	}
	b = append([]byte(fmt.Sprintf("AM_OUTBOX_FILE %d\n", outbox.MaxBytes)), make([]byte, 64)...)
	if o, err := ReadOpening(bufioOf(b)); err != nil || o.Len != outbox.MaxBytes {
		t.Fatal("exactly the cap must open", err)
	}
}

func TestLengthsLongerThanTwentyDigitsAreRefusedEvenWhenTheyParse(t *testing.T) {
	if _, err := ReadOpening(bufioOf([]byte("AM_OUTBOX_TOO_LARGE 000000000000000000005\n"))); err == nil {
		t.Fatal("21-digit size accepted")
	}
	if o, err := ReadOpening(bufioOf([]byte("AM_OUTBOX_TOO_LARGE 00000000000000000005\n"))); err != nil || o.Len != 5 {
		t.Fatal("20 digits must parse", err)
	}
}
