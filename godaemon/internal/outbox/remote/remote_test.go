package remote

import (
	"bufio"
	"strings"
	"testing"
)

func TestRemoteDirNormalizesHomeAndRejectsBadIDs(t *testing.T) {
	if d, ok := RemoteDir("//home//u/", "", false, "01ABC"); !ok || !strings.HasSuffix(d, "/outbox/01ABC") || !strings.HasPrefix(d, "/home/u/") {
		t.Fatalf("%q %v", d, ok)
	}
	for _, c := range [][2]string{{"/home/u", "a-b"}, {"rel", "01"}, {"/home/../x", "01"}, {"/h", ""}} {
		if _, ok := RemoteDir(c[0], "", false, c[1]); ok {
			t.Fatalf("%v accepted", c)
		}
	}
}

func TestParseListNeedsBothMarkersAndSortsNewestFirst(t *testing.T) {
	if _, ok := ParseList("AM_OUTBOX_OK\n", 0); ok {
		t.Fatal("missing DONE accepted")
	}
	out := "AM_OUTBOX_OK\n3 100 100\t68690a\ta.txt\n5 200 50\t68690a\tb.txt\n4 50 300\t68690a\tc.txt\n1 1 1\t\t.hidden\nAM_OUTBOX_DONE\n"
	files, ok := ParseList(out, 150)
	if !ok || len(files) != 3 || files[0].Name != "c.txt" || files[0].Modified != 50 || files[0].Landed != 300 || *files[0].ExpiresAt != 3900 || *files[0].RemainingSecs != 3750 {
		t.Fatalf("%+v", files)
	}
	if files[1].Name != "b.txt" || files[1].Landed != 200 || *files[1].ExpiresAt != 3800 || *files[1].RemainingSecs != 3650 {
		t.Fatalf("%+v", files)
	}
	keep, _ := ParseListKeep(out, 150)
	if keep[0].ExpiresAt != nil || keep[0].Landed != 300 {
		t.Fatal("keep list expiry/landed mismatch")
	}
}

func TestSafeNameStripsTheDirAndRefusesHiddenAndTraversal(t *testing.T) {
	if n, ok := SafeName("/o", "/o/a/b.txt"); !ok || n != "a/b.txt" {
		t.Fatalf("%q", n)
	}
	for _, r := range []string{"", "../x", "a/.git/x", "a//b", "x\\y", "a\nb"} {
		if _, ok := SafeName("/o", r); ok {
			t.Fatalf("%q accepted", r)
		}
	}
}

func TestReadOpeningParsesEachHeader(t *testing.T) {
	o, err := ReadOpening(bufio.NewReader(strings.NewReader("AM_OUTBOX_FILE 3\nabc")))
	if err != nil || o.Kind != OpeningFile || string(o.Head) != "abc" {
		t.Fatalf("%+v %v", o, err)
	}
	if o, _ := ReadOpening(bufio.NewReader(strings.NewReader("AM_OUTBOX_MISSING\n"))); o.Kind != OpeningMissing {
		t.Fatal("missing")
	}
	if _, err := ReadOpening(bufio.NewReader(strings.NewReader("AM_OUTBOX_FILE -1\n"))); err == nil {
		t.Fatal("bad length accepted")
	}
}

func TestDeleteResultsMapLikeRust(t *testing.T) {
	if k, m := ParseDeleteResult("failed: boom\n"); k != DeleteFailed || m != "boom" {
		t.Fatal(k, m)
	}
	if k, _ := ParseDeleteResult(" deleted "); k != DeleteDone {
		t.Fatal(k)
	}
}
