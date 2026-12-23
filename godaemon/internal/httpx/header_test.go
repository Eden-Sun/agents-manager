package httpx

import "testing"

func TestHeaderTextOKAcceptsVisibleASCIIAndTabOnly(t *testing.T) {
	for _, ok := range []string{"", "plain", "a b\tc", "~!@#", " "} {
		if !HeaderTextOK(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"a\nb", "a\rb", "a\x00b", "a\x7fb", "caf\xc3\xa9", "\x1f"} {
		if HeaderTextOK(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestStripPortRemovesOnlyANumericPort(t *testing.T) {
	for in, want := range map[string]string{
		"example.com":      "example.com",
		"example.com:8080": "example.com",
		"example.com:":     "example.com:",
		"example.com:80a":  "example.com:80a",
		"[::1]:7788":       "[::1]",
		"[::1]":            "[::1]",
		"::1":              ":",
		"127.0.0.1:1":      "127.0.0.1",
		"":                 "",
		":80":              "",
		"a:b:443":          "a:b",
	} {
		if got := StripPort(in); got != want {
			t.Errorf("StripPort(%q) = %q, want %q", in, got, want)
		}
	}
}
