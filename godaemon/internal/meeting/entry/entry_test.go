package entry

import (
	"strings"
	"testing"
)

func TestThePasswordIsFoundAsAWholeTokenOnly(t *testing.T) {
	for _, c := range []struct{ text, password, want string }{
		{"the code is 2026.", "2026", "the code is •••."},
		{"密碼是2026喔", "2026", "密碼是•••喔"},
		{"2026", "2026", "•••"},
		{"2026 2026,2026", "2026", "••• •••,•••"},
		{"order 120267, 20261 and x2026", "2026", "order 120267, 20261 and x2026"},
		{"12026 then 2026", "2026", "12026 then •••"},
		{"cat, concatenate, Cat", "cat", "•••, concatenate, Cat"},
		{"a!b! x!b!c", "!b!", "a••• x•••c"},
		{"會議室密碼", "密碼", "會議室•••"},
		{"aaa", "aa", "aaa"},
		{"nothing here", "2026", "nothing here"},
		{"2026", "", "2026"},
	} {
		if got := Hide(c.text, "", c.password); got != c.want {
			t.Errorf("%q in %q: %q, want %q", c.password, c.text, got, c.want)
		}
		if got := HasPassword(c.text, c.password); got != (c.text != c.want) {
			t.Errorf("%q in %q: found %v", c.password, c.text, got)
		}
	}
	const link = "https://meet.example/x?pwd=2026"
	if got := Hide("go to "+link+"1 with 2026", link, "2026"); got != "go to •••1 with •••" {
		t.Error(got)
	}
}

func TestLinksAndPasswords(t *testing.T) {
	long := "https://meet.example/"
	for link, want := range map[string]bool{
		long + "x": true, long + strings.Repeat("x", maxLink-len(long)): true, long + strings.Repeat("x", maxLink-len(long)+1): false,
		long + "a b": false, long + `a\b`: false, long + "\n": false, long + "\xff": false, "http://meet.example/": false, "https://": false, "https://u:p@meet.example/": false, "": false,
	} {
		if Link(link) != want {
			t.Errorf("link of %d bytes: %v", len(link), !want)
		}
	}
	for password, want := range map[string]bool{
		"1": true, "a b!": true, "密碼": true, strings.Repeat("1", maxPassword): true, strings.Repeat("1", maxPassword+1): false, "": false, "1\r": false, "\xff": false,
	} {
		if Password(password) != want {
			t.Errorf("password of %d bytes: %v", len(password), !want)
		}
	}
}
