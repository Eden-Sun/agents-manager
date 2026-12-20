package projectrelocate

import "testing"

func TestNormalizePathWindowsRejectsDotDotWithForwardSlashes(t *testing.T) {
	for _, badPath := range []string{`C:/a/../b`, `C:/a/./b`, `C:/a//b`, `C:\a\..\b`, `C:/a/b/../c`} {
		if _, err := NormalizePath(badPath); err == nil {
			t.Fatalf("%q must be refused", badPath)
		}
	}
	if p, err := NormalizePath("C:/a/b"); err != nil || p != `C:\a\b` {
		t.Fatalf("NormalizePath(C:/a/b) = %q %v", p, err)
	}
}
