package admin

import (
	"testing"
)

func TestPhotoFallbackEscapedString(t *testing.T) {
	got := photoFallback(2, "STAT", "NONE")
	want := "payload=$(printf '%d\\tNONE' \"0\")\nlen=$(printf '%s' \"$payload\" | wc -c | tr -d ' ')\nprintf 'STAT %d\\n%s\\n' \"$len\" \"$payload\"\n" +
		"payload=$(printf '%d\\tNONE' \"1\")\nlen=$(printf '%s' \"$payload\" | wc -c | tr -d ' ')\nprintf 'STAT %d\\n%s\\n' \"$len\" \"$payload\"\n"
	if got != want {
		t.Fatalf("fallback:\n%s", got)
	}
}

func TestRustFormatterHandlesBracesAndRefusesUnknownNames(t *testing.T) {
	if got := rustFormat("a{{b}} {x}", map[string]string{"x": "{y}"}); got != "a{b} {y}" {
		t.Fatal(got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("missing argument must panic")
		}
	}()
	rustFormat("{nope}", nil)
}

func TestRemoteOutboxDirMatchesRust(t *testing.T) {
	for _, c := range []struct {
		home, inst string
		has        bool
		bot, want  string
		ok         bool
	}{
		{"/home/u", "", false, "B1", "/home/u/.config/agents-manager/outbox/B1", true},
		{"/home//u/", "dev", true, "B1", "/home/u/.config/agents-manager/instances/dev/outbox/B1", true},
		{"/", "", false, "B1", "/.config/agents-manager/outbox/B1", true},
		{"/home/../etc", "", false, "B1", "", false},
		{"relative", "", false, "B1", "", false},
		{"/home/u", "", false, "B-1", "", false},
		{"/home/u", "", false, "", "", false},
		{"/home/u\n", "", false, "B1", "", false},
	} {
		got, ok := RemoteOutboxDir(c.home, c.inst, c.has, c.bot)
		if got != c.want || ok != c.ok {
			t.Errorf("%+v: %q %v", c, got, ok)
		}
	}
}

func TestRustFileNameOfWorkspace(t *testing.T) {
	for in, want := range map[string]string{"/a/b": "b", "/a/b/": "b", "/a/b/.": "b", "/a/..": "", "/": "", "": "", "./x": "x", ".": ""} {
		if got := rustFileName(in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
}
