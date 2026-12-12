package patrol

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/buildid"
)

func TestCurrentBuildUsesInjectedRevisionAndMarksDirty(t *testing.T) {
	oldRev, oldMod := buildid.Revision, buildid.Modified
	t.Cleanup(func() {
		buildid.Revision, buildid.Modified = oldRev, oldMod
	})

	const full = "0123456789abcdef0123456789abcdef01234567"
	buildid.Revision, buildid.Modified = full, "false"
	got := CurrentBuild()
	if got.SHAFull != full || got.SHA != full[:shortSHALen] || got.Dirty {
		t.Fatalf("clean injected build = %+v", got)
	}

	buildid.Revision, buildid.Modified = full, "true"
	got = CurrentBuild()
	if got.SHAFull != full || got.SHA != full[:shortSHALen] || !got.Dirty {
		t.Fatalf("dirty injected build = %+v", got)
	}

	buildid.Revision, buildid.Modified = full, ""
	if got = CurrentBuild(); !got.Dirty {
		t.Fatalf("omitted modified flag must stay dirty: %+v", got)
	}

	buildid.Revision, buildid.Modified = unknownSHA, "false"
	got = CurrentBuild()
	if got.SHA != unknownSHA || got.SHAFull != unknownSHA || !got.Dirty {
		t.Fatalf("unknown injected build = %+v", got)
	}
}
