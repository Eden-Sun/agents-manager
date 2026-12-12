package herdrshim

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const rustHerdrShimSource = "../../../crates/am-base/src/herdr_shim.rs"

func rustShimSHLiteral(t *testing.T) string {
	t.Helper()
	src, err := os.ReadFile(rustHerdrShimSource)
	if err != nil {
		t.Fatal(err)
	}
	const open = `pub const SHIM_SH: &str = r##"`
	const closer = `"##;`
	s := string(src)
	start := strings.Index(s, open)
	if start < 0 {
		t.Fatal("SHIM_SH literal not found in herdr_shim.rs")
	}
	start += len(open)
	end := strings.Index(s[start:], closer)
	if end < 0 {
		t.Fatal("SHIM_SH literal end not found in herdr_shim.rs")
	}
	return s[start : start+end]
}

func TestHerdrShimMatchesRustSourceLiteral(t *testing.T) {
	if got, want := HerdrShim(), rustShimSHLiteral(t); got != want {
		t.Fatalf("embedded herdr shim drifted from crates/am-base/src/herdr_shim.rs SHIM_SH (len %d vs %d)", len(got), len(want))
	}
}

func TestAgmShimMatchesScriptsAgmPy(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "scripts", "agm.py"))
	if err != nil {
		t.Fatal(err)
	}
	if got := AgmShim(); got != string(src) {
		t.Fatalf("embedded agm.py drifted from scripts/agm.py (len %d vs %d)", len(got), len(src))
	}
}

func TestEveryShimEndsWithNewline(t *testing.T) {
	for _, sh := range Shims() {
		if !strings.HasSuffix(sh.Content, "\n") {
			t.Fatalf("%s must end with a newline", sh.Name)
		}
	}
}

func TestShimTableOrderAndNames(t *testing.T) {
	want := []string{NameHerdr, NameCargo, NamePkill, NameKillall, NameAgm, NameMuse}
	got := Shims()
	if len(got) != len(want) {
		t.Fatalf("shim table = %+v, want %v", got, want)
	}
	for i, n := range want {
		if got[i].Name != n {
			t.Fatalf("shim table = %+v, want %v", got, want)
		}
	}
}

func TestRemoteSyncScriptRejectsUnknownShimName(t *testing.T) {
	if _, err := RemoteSyncScript([]string{"/D/b"}, []string{"nope"}, false); err == nil {
		t.Fatal("an unknown shim name must fail instead of reporting success without doing anything")
	}
}

func TestRemoteSyncScriptRejectsShimWithoutTrailingNewline(t *testing.T) {
	_, err := remoteSyncScript([]Shim{{Name: NameHerdr, Content: "#!/bin/sh"}}, []string{"/D/b"}, []string{NameHerdr}, false)
	if err == nil {
		t.Fatal("expected an error for a shim without a trailing newline")
	}
}

func TestRemoteSyncScriptQuotesDirectories(t *testing.T) {
	got, err := RemoteSyncScript([]string{"/a b/it's"}, []string{NameHerdr}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `for D in '/a b/it'\''s'; do`) {
		t.Fatalf("directory not single-quoted:\n%s", got)
	}
}

func TestParseRemoteSyncFailureCases(t *testing.T) {
	if _, err := ParseRemoteSync(""); err == nil {
		t.Fatal("empty output must not be a success")
	}
	if _, err := ParseRemoteSync("AM_SHIM_UPDATED /b herdr\n"); err == nil {
		t.Fatal("output without the end marker must not be a success")
	}
	if _, err := ParseRemoteSync("AM_SHIM_SYNC_FAILED truncated herdr\n"); err == nil {
		t.Fatal("explicit script failure must be an error")
	}
}

func TestParseRemoteSyncAcceptsCRLFLikeRustLines(t *testing.T) {
	got := parseOK(t, "AM_SHIM_UPDATED /b herdr\r\nAM_SHIM_SYNC_DONE\r\n")
	if len(got.Updated) != 1 || got.Updated[0] != "/b herdr" {
		t.Fatalf("parsed = %+v", got)
	}
	if _, err := ParseRemoteSync("AM_SHIM_SYNC_DONE\r"); err == nil {
		t.Fatal("a final line without \\n keeps its \\r in Rust lines(), so the marker must not match")
	}
}

func TestParseRemoteSyncCollectsUpdatedAndFailed(t *testing.T) {
	got, err := ParseRemoteSync("AM_SHIM_UPDATED /b herdr\nAM_SHIM_FAILED /c agm\nAM_SHIM_SYNC_DONE\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Updated) != 1 || got.Updated[0] != "/b herdr" || len(got.Failed) != 1 || got.Failed[0] != "/c agm" {
		t.Fatalf("parsed = %+v", got)
	}
	empty, err := ParseRemoteSync("AM_SHIM_SYNC_DONE\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(empty.Updated) != 0 || len(empty.Failed) != 0 {
		t.Fatalf("expected no changes, got %+v", empty)
	}
}

func TestSyncRemoteReturnsParsedResult(t *testing.T) {
	log := portstest.NewCallLog()
	exec := portstest.NewFakeHostExecPort(log)
	exec.SetExecResult("/bin/sh -s", ports.ExecResult{Stdout: "AM_SHIM_UPDATED /b herdr\nAM_SHIM_SYNC_DONE\n"})
	fence := ports.HostFence{HostID: "m4p", Generation: 1}
	got, err := SyncRemote(context.Background(), exec, fence, []string{"/b"}, []string{NameHerdr}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Updated) != 1 || got.Updated[0] != "/b herdr" {
		t.Fatalf("updated = %+v", got)
	}
}

func TestSyncRemoteNonZeroExitIsAnError(t *testing.T) {
	log := portstest.NewCallLog()
	exec := portstest.NewFakeHostExecPort(log)
	exec.SetExecResult("/bin/sh -s", ports.ExecResult{Stdout: "AM_SHIM_SYNC_DONE\n", Stderr: "boom", ExitCode: 255})
	_, err := SyncRemote(context.Background(), exec, ports.HostFence{HostID: "m4p", Generation: 1}, []string{"/b"}, []string{NameHerdr}, false)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected ssh failure carrying stderr, got %v", err)
	}
}

func TestSyncRemoteExecErrorPropagates(t *testing.T) {
	log := portstest.NewCallLog()
	exec := portstest.NewFakeHostExecPort(log)
	fence := ports.HostFence{HostID: "m4p", Generation: 1}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := SyncRemote(cancelled, exec, fence, []string{"/b"}, []string{NameHerdr}, false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled to survive wrapping, got %v", err)
	}
}
