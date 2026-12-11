package poller

import (
	"os"
	"strings"
	"testing"
)

func TestTurnEchoSQLMatchesTheRustSourceVerbatim(t *testing.T) {
	for path, want := range map[string]string{
		"../../../../crates/am-base/src/db.rs":                    sqlTurnUserMessages,
		"../../../../crates/am-lifecycle/src/lifecycle/poller.rs": sqlTurnPromptText,
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"`+want+`"`) {
			t.Errorf("%s no longer has %q", path, want)
		}
	}
}
