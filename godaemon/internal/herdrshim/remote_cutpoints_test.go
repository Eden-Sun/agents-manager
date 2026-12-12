package herdrshim

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRemoteSyncScriptCutOffAnywhereBeforeTheLoopEndsChangesNothing(t *testing.T) {
	d := t.TempDir()
	bot := filepath.Join(d, "bot")
	writeShimFile(t, filepath.Join(bot, "bin", NameHerdr), "#!/bin/sh\n# 舊版\n", 0o755)
	writeShimFile(t, filepath.Join(bot, "bin", NameCargo), "#!/bin/sh\n# 舊版 cargo\n", 0o755)
	script, err := RemoteSyncScript([]string{bot}, []string{NameHerdr, NameCargo}, false)
	if err != nil {
		t.Fatal(err)
	}
	loopEnd := strings.Index(script, "\ndone\necho AM_SHIM_SYNC_DONE")
	if loopEnd <= 0 {
		t.Fatalf("the outer loop's end is not where the script layout says it is")
	}
	step := max(loopEnd/40, 1)
	cuts := 0
	for c := 1; c < loopEnd; c += step {
		cuts++
		out := runScript(t, script[:c], "")
		if _, err := ParseRemoteSync(out); err == nil {
			t.Fatalf("cut=%d: a cut-off script must not parse as success:\n%s", c, out)
		}
		if got, _ := os.ReadFile(filepath.Join(bot, "bin", NameHerdr)); string(got) != "#!/bin/sh\n# 舊版\n" {
			t.Fatalf("cut=%d: herdr changed", c)
		}
		if got, _ := os.ReadFile(filepath.Join(bot, "bin", NameCargo)); string(got) != "#!/bin/sh\n# 舊版 cargo\n" {
			t.Fatalf("cut=%d: cargo changed", c)
		}
		names := entriesOf(t, filepath.Join(bot, "bin"))
		slices.Sort(names)
		if !slices.Equal(names, []string{NameCargo, NameHerdr}) {
			t.Fatalf("cut=%d: leftovers %v", c, names)
		}
	}
	if cuts < 20 {
		t.Fatalf("only %d cut points were tried", cuts)
	}
}
