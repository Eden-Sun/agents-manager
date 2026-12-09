package hosts

import (
	"strings"
	"testing"
)

func TestRemoteCanonicalDirRefusesANewlineInsteadOfTruncating(t *testing.T) {
	run := func(string) (string, error) { return "/home/u/a\nb\n", nil }
	if got, err := RemoteCanonicalDir(run, "/home/u/a\nb"); err == nil {
		t.Fatalf("a newline path must be refused, got %q", got)
	}
}

func TestRemoteCanonicalDirPreservesTrailingSpacesInThePath(t *testing.T) {
	run := func(string) (string, error) { return "/home/u/project  \n", nil }
	got, err := RemoteCanonicalDir(run, "/home/u/project  ")
	if err != nil || got != "/home/u/project  " {
		t.Fatalf("got %q %v", got, err)
	}
	listing, err := ParseDirListing("AM_HOME=/home/u  \nAM_PATH=/home/u/project  \nAM_PARENT=/home/u  \n", true)
	if err != nil {
		t.Fatal(err)
	}
	if listing.Home != "/home/u  " || listing.Path != "/home/u/project  " || listing.Parent == nil || *listing.Parent != "/home/u  " {
		t.Fatalf("listing %+v", listing)
	}
}

func TestRemoteCanonicalDirScriptExpandsOnlyALeadingHome(t *testing.T) {
	if s := RemoteCanonicalDirScript("~"); !strings.HasPrefix(s, `cd -- "$HOME" `) {
		t.Fatalf("~ script %q", s)
	}
	if s := RemoteCanonicalDirScript("~/a b"); !strings.HasPrefix(s, `cd -- "$HOME"/'a b' `) {
		t.Fatalf("~/ script %q", s)
	}
	if s := RemoteCanonicalDirScript("/x/~/y"); !strings.HasPrefix(s, `cd -- '/x/~/y' `) {
		t.Fatalf("literal script %q", s)
	}
}

func TestParseCanonicalDirTreatsTheSentinelAndEmptyAsMissing(t *testing.T) {
	for _, out := range []string{"AM_ERR\n", "", "\n"} {
		if _, err := ParseCanonicalDir(out, "/nope"); err == nil {
			t.Fatalf("%q must be reported as missing", out)
		}
	}
}
