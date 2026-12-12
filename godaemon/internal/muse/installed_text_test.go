package muse

import "testing"

func TestTheInstalledNoticeAppearsOnlyForANewerKnownVersion(t *testing.T) {
	text, ok := InstalledText("1.4.29", "1.4.28")
	if !ok || text != "muse 有新版 1.4.29（這個 run 跑的是 1.4.28），已安裝，重啟套用" {
		t.Fatalf("%q %v", text, ok)
	}
	for _, c := range [][2]string{
		{"1.4.28", "1.4.28"},
		{"1.4.27", "1.4.28"},
		{"", "1.4.28"},
		{"1.4.29", ""},
		{"not a version", "1.4.28"},
		{"1.4.29", "not a version"},
	} {
		if got, ok := InstalledText(c[0], c[1]); ok {
			t.Fatalf("disk %q running %q wrote a notice: %q", c[0], c[1], got)
		}
	}
}
