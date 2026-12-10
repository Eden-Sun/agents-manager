package ports

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func TestHerdrProcessInfoReadsTheSameWireAsTheHerdrClient(t *testing.T) {
	for _, wire := range []string{
		`{"argv":["claude","--model","opus"],"argv0":"claude","pid":42}`,
		`{"argv":[],"argv0":"/bin/zsh","pid":7}`,
		`{"argv0":"-zsh"}`,
		`{"argv":["npm","run","dev"]}`,
		`{}`,
	} {
		var port HerdrProcessInfo
		if err := json.Unmarshal([]byte(wire), &port); err != nil {
			t.Fatalf("%s: %v", wire, err)
		}
		var ref herdr.ProcessInfo
		if err := json.Unmarshal([]byte(wire), &ref); err != nil {
			t.Fatalf("%s: %v", wire, err)
		}
		want := strings.Join(ref.Argv, " ")
		if len(ref.Argv) == 0 && ref.Argv0 != nil {
			want = *ref.Argv0
		}
		if port.Command() != want {
			t.Errorf("%s: Command() = %q, want %q", wire, port.Command(), want)
		}
		if (port.PID == nil) != (ref.Pid == nil) || (port.PID != nil && *port.PID != *ref.Pid) {
			t.Errorf("%s: pid differs", wire)
		}
		if (port.Argv0 == nil) != (ref.Argv0 == nil) || len(port.Argv) != len(ref.Argv) {
			t.Errorf("%s: argv fields differ: %+v vs %+v", wire, port, ref)
		}
	}
	var shell HerdrPaneShell
	if err := json.Unmarshal([]byte(`{"shell_pid":500,"foreground_processes":[{"argv":["top"],"pid":501}]}`), &shell); err != nil {
		t.Fatal(err)
	}
	if shell.ShellPID == nil || *shell.ShellPID != 500 || shell.ForegroundProcesses[0].Command() != "top" {
		t.Fatalf("%+v", shell)
	}
}
