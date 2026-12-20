package herdr

import "testing"

func TestPipeAddress(t *testing.T) {
	for path, want := range map[string]string{
		`\\.\pipe\C:\herdr\herdr.sock`: `\\.\pipe\C:\herdr\herdr.sock`,
		`C:\herdr\herdr.sock`:          `\\.\pipe\C:\herdr\herdr.sock`,
		`herdr.sock`:                   `\\.\pipe\herdr.sock`,
		``:                             `\\.\pipe\`,
		`\\.\pipe\`:                    `\\.\pipe\`,
		`\\other\pipe\x`:               `\\.\pipe\\\other\pipe\x`,
	} {
		if got := pipeAddress(path); got != want {
			t.Fatalf("pipeAddress(%q) = %q, want %q", path, got, want)
		}
	}
}
