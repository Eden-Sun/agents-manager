package upstreamupdate

import (
	"strings"
	"testing"
)

func TestMuseVersionLookupUsesItsOwnCommandWithoutAutoUpdate(t *testing.T) {
	got := InstalledVersionScript("muse")
	for _, want := range []string{
		`command -v muse`,
		`MUSE_NO_AUTO_UPDATE=1 "$p" --version 2>/dev/null </dev/null | head -1 | tr -d '\r'`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("version script missing %q: %s", want, got)
		}
	}
}

func TestUpdateKindsIncludeMuseAlongsideTheOtherFive(t *testing.T) {
	want := [6]string{"claude", "codex", "herdr", "grok", "agy", "muse"}
	if Kinds != want {
		t.Fatalf("update kinds = %v, want %v", Kinds, want)
	}
}
