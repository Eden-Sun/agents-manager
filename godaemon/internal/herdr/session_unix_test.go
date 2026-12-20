//go:build unix

package herdr

import "testing"

func TestSessionSocketPaths(t *testing.T) {
	if got := SessionSocket("/h", "default"); got != "/h/.config/herdr/herdr.sock" {
		t.Fatal(got)
	}
	if got := SessionSocket("/h", "dev"); got != "/h/.config/herdr/sessions/dev/herdr.sock" {
		t.Fatal(got)
	}
}
