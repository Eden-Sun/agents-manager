//go:build unix

package voicecall

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestTheToolSettingIsReadTheSameHereAndOnAMac(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "it's here")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, ".claude.json")
	remote := func() ToolState {
		out, err := exec.Command("/bin/sh", "-c", ToolStateScript(file)).Output()
		if err != nil {
			return ToolsUnknown
		}
		return ToolStateOf(string(out))
	}
	if got := remote(); got != ToolsUnknown || ReadToolState(dir) != got {
		t.Errorf("no file: %v", got)
	}
	for body, want := range map[string]ToolState{
		`{"a":1,"voiceRequestsWhileLocked":true}`:                     ToolsAllowed,
		"{\n  \"voiceRequestsWhileLocked\": true,\n  \"b\": 2\n}":     ToolsAllowed,
		`{"voiceRequestsWhileLocked":false}`:                          ToolsBlocked,
		`{}`:                                                          ToolsBlocked,
		`{"said":"set \"voiceRequestsWhileLocked\": true","x":false}`: ToolsBlocked,
	} {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if here, there := ReadToolState(dir), remote(); here != want || there != want {
			t.Errorf("%s: here %v, on the Mac %v, want %v", body, here, there, want)
		}
	}
}
