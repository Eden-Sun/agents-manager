package agytty

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func TestLocalWindowsPaneNeverRunsPOSIXEchoCommands(t *testing.T) {
	sh := &fakeShell{}
	agy := fakeProcs{procs: []herdr.ProcessInfo{proc([]string{"agy"}, pid(42))}}
	if got := RestoreEcho(t.Context(), sh, "local", agy, "p1"); got != Skip || len(sh.scripts) != 0 {
		t.Fatalf("local restore returned %v and ran %q", got, sh.scripts)
	}
}
