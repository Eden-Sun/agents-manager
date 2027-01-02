package runwire

import (
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestADaemonRestartedChildNeverGetsClaudeInChrome(t *testing.T) {
	if got := botArgs(db.Bot{ArgsJSON: `["--chrome","-x","--no-chrome","--chrome=true"]`}); !slices.Equal(got, []string{"-x"}) {
		t.Fatal(got)
	}
}
