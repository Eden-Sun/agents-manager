package utf8lossy

import "testing"

func TestEachInvalidSubpartBecomesOneReplacementLikeRust(t *testing.T) {
	for in, want := range map[string]string{
		"ok 中":                  "ok 中",
		"a\xff\xfeb":            "a\uFFFD\uFFFDb",
		"\xe4\xb8":              "\uFFFD",
		"\xe4\xb8x":             "\uFFFDx",
		"\x80\x80":              "\uFFFD\uFFFD",
		"\xed\xa0\x80":          "\uFFFD\uFFFD\uFFFD",
		"\xf0\x80\x80":          "\uFFFD\uFFFD\uFFFD",
		"\xf0\x9f\x98 \xc3\xa9": "\uFFFD é",
	} {
		if got := String([]byte(in)); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}
