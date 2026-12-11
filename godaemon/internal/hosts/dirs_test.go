package hosts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDirScriptsRefuseCredentialDirectories(t *testing.T) {
	home := t.TempDir()
	for _, d := range []string{".gemini/antigravity-cli", "project"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	list := func(p string) error {
		out, err := runSh(t, DirListScript(p, true, true), home, "")
		if err != nil {
			t.Fatal(err)
		}
		_, perr := ParseDirListing(out, true)
		return perr
	}
	if err := list("~/.gemini"); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("~/.gemini: %v", err)
	}
	if err := list("~/.gemini/antigravity-cli"); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("~/.gemini/antigravity-cli: %v", err)
	}
	if err := list("~/project"); err != nil {
		t.Fatalf("~/project should list: %v", err)
	}
	mk := func(parent, name string) error {
		out, err := runSh(t, MakeDirScript(parent, name), home, "")
		if err != nil {
			t.Fatal(err)
		}
		_, perr := ParseMakeDir(out)
		return perr
	}
	if err := mk("~/.gemini", "x"); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("make under ~/.gemini: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "x")); err == nil {
		t.Fatal("nothing may be created under the credential dir")
	}
	if err := mk("~", ".gemini"); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("make ~/.gemini: %v", err)
	}
}

func TestParseDirListingSortsFiltersAndKeepsSpaces(t *testing.T) {
	out := "AM_HOME=/home/u  \nAM_PATH=/home/u/project  \nAM_PARENT=/home/u  \n" +
		"AM_D\tb\t1\nAM_D\tA\t0\nAM_D\t.hidden\t0\nAM_D\tbad\x01name\t0\nAM_TRUNC=1\n"
	got, err := ParseDirListing(out, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Home != "/home/u  " || got.Path != "/home/u/project  " || got.Parent == nil || *got.Parent != "/home/u  " {
		t.Fatalf("%+v", got)
	}
	if len(got.Entries) != 2 || got.Entries[0].Name != "A" || got.Entries[1].Name != "b" || !got.Entries[1].Git {
		t.Fatalf("entries %+v", got.Entries)
	}
	if got.Entries[0].Path != "/home/u/project  /A" {
		t.Fatalf("path %q", got.Entries[0].Path)
	}
	if !got.Truncated {
		t.Fatal("truncated flag")
	}
}

func TestParseDirListingErrorsAndRoot(t *testing.T) {
	if _, err := ParseDirListing("AM_ERR=no such directory\n", true); err == nil {
		t.Fatal("AM_ERR must be an error")
	}
	if _, err := ParseDirListing("AM_HOME=/h\n", true); err == nil {
		t.Fatal("a listing with no path is an error")
	}
	got, err := ParseDirListing("AM_PATH=/\nAM_PARENT=/\n", true)
	if err != nil || got.Parent != nil || got.Entries == nil {
		t.Fatalf("root listing: %+v %v", got, err)
	}
	if _, err := ParseDirListing("AM_PATH=/a\nAM_D\t.x\t0\n", false); err != nil {
		t.Fatal(err)
	}
}

func TestParseMakeDirOutcomes(t *testing.T) {
	if got, err := ParseMakeDir("AM_PATH=/home/u/new  \n"); err != nil || got.Exists || got.Path != "/home/u/new" {
		t.Fatalf("created: %+v %v", got, err)
	}
	if got, err := ParseMakeDir("AM_EXISTS=1\n"); err != nil || !got.Exists {
		t.Fatalf("exists: %+v %v", got, err)
	}
	if _, err := ParseMakeDir("AM_ERR=forbidden directory\n"); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("error line must fail with its reason: %v", err)
	}
	if _, err := ParseMakeDir(""); err == nil {
		t.Fatal("no path must fail")
	}
	if _, err := ParseMakeDir("garbage\n"); err == nil {
		t.Fatal("output without a known line must fail")
	}
}
