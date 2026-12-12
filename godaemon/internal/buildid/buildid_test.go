package buildid

import (
	"strings"
	"testing"
)

func withInjected(t *testing.T, rev, modified string) {
	t.Helper()
	oldRev, oldModified := Revision, Modified
	Revision, Modified = rev, modified
	t.Cleanup(func() { Revision, Modified = oldRev, oldModified })
}

func TestInjectedRevisionWinsOverBuildInfo(t *testing.T) {
	withInjected(t, "0123456789abcdef0123456789abcdef01234567", "false")
	rev, modified := Info()
	if rev != "0123456789abcdef0123456789abcdef01234567" || modified != "false" || !Clean() {
		t.Fatalf("Info() = %q, %q, clean=%v", rev, modified, Clean())
	}
}

func TestVersionLineIsThreeTokensAndMarksDirty(t *testing.T) {
	withInjected(t, "abc", "true")
	fields := strings.Fields(VersionLine())
	if len(fields) != 3 || fields[0] != "agents-managerd-go" || fields[2] != "abc-dirty" {
		t.Fatalf("version line = %q", VersionLine())
	}
	withInjected(t, "abc", "")
	if got := strings.Fields(VersionLine())[2]; got != "abc-dirty" || Clean() {
		t.Fatalf("omitted Modified must fail closed as dirty, got %q clean=%v", got, Clean())
	}
	withInjected(t, "abc-dirty", "false")
	if rev, mod := Info(); rev != "abc" || mod != "true" || Clean() {
		t.Fatalf("dirty suffix must force dirty, got rev=%q mod=%q clean=%v", rev, mod, Clean())
	}
	if got := strings.Fields(VersionLine())[2]; got != "abc-dirty" {
		t.Fatalf("dirty suffix version line = %q", got)
	}
	withInjected(t, Unknown, "false")
	if Clean() || strings.Fields(VersionLine())[2] != Unknown {
		t.Fatalf("unknown revision must stay unknown and unclean: %q clean=%v", VersionLine(), Clean())
	}
	withInjected(t, "abc", "false")
	if got := strings.Fields(VersionLine())[2]; got != "abc" || !Clean() {
		t.Fatalf("clean build prints %q clean=%v", got, Clean())
	}
}

func TestVersionLineWithoutAnyRevisionIsUnknown(t *testing.T) {
	withInjected(t, "", "")
	if rev, _ := Info(); rev != "" {
		t.Skip("test binary carries vcs info")
	}
	if got := strings.Fields(VersionLine())[2]; got != Unknown {
		t.Fatalf("version line revision = %q", got)
	}
}
