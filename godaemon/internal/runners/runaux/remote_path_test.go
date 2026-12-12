package runaux

import (
	"context"
	"strings"
	"testing"
)

const remoteCodexPath = "export PATH='/opt/node/bin':\"$HOME\"'/.local/bin':\"$PATH\"\n"

func TestRemoteExecRunsUnderTheHostRemotePath(t *testing.T) {
	r := newRig(t)
	r.hosts.remote = map[string]string{"m4p": "/opt/node/bin:~/.local/bin"}
	if _, err := r.models.execOK(context.Background(), "m4p", "codex -V\n", 0); err != nil {
		t.Fatal(err)
	}
	if len(r.exec.scripts) != 1 || r.exec.scripts[0] != remoteCodexPath+"codex -V\n" {
		t.Fatalf("scripts: %q", r.exec.scripts)
	}
}

func TestCodexRemoteRPCRunsUnderTheRemotePath(t *testing.T) {
	r := newRig(t)
	r.tools.cached["m4p/codex"] = "codex"
	r.hosts.remote = map[string]string{"m4p": "/opt/node/bin:~/.local/bin"}
	r.exec.routes = []execRoute{{contains: "app-server", out: `{"id":2,"result":{"data":[]}}`}}
	if _, err := r.models.codexRPCIn(context.Background(), "m4p", nil, "model/list", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if len(r.exec.scripts) != 1 || !strings.HasPrefix(r.exec.scripts[0], remoteCodexPath) {
		t.Fatalf("scripts: %q", r.exec.scripts)
	}
}

func TestLocalExecKeepsTheScriptVerbatim(t *testing.T) {
	r := newRig(t)
	r.hosts.remote = map[string]string{"local": "/opt/node/bin"}
	if _, err := r.models.execOK(context.Background(), localHost, "codex -V\n", 0); err != nil {
		t.Fatal(err)
	}
	if len(r.exec.scripts) != 1 || r.exec.scripts[0] != "codex -V\n" {
		t.Fatalf("scripts: %q", r.exec.scripts)
	}
}

func TestUnsetRemotePathKeepsTheScriptVerbatim(t *testing.T) {
	r := newRig(t)
	if _, err := r.models.execOK(context.Background(), "m4p", "codex -V\n", 0); err != nil {
		t.Fatal(err)
	}
	if len(r.exec.scripts) != 1 || r.exec.scripts[0] != "codex -V\n" {
		t.Fatalf("scripts: %q", r.exec.scripts)
	}
}

func TestRemotePathQuotesSpacesAndSingleQuotes(t *testing.T) {
	r := newRig(t)
	r.hosts.remote = map[string]string{"m4p": "/opt/my dir/it's"}
	if _, err := r.models.execOK(context.Background(), "m4p", "true\n", 0); err != nil {
		t.Fatal(err)
	}
	want := "export PATH='/opt/my dir/it'\\''s':\"$PATH\"\n" + "true\n"
	if len(r.exec.scripts) != 1 || r.exec.scripts[0] != want {
		t.Fatalf("scripts: %q want %q", r.exec.scripts, want)
	}
}

func TestRemoteExecRefusesWhenTheGenerationChangedBeforeTheRemotePathWasRead(t *testing.T) {
	r := newRig(t)
	r.hosts.stale = map[string]bool{"m4p": true}
	if _, err := r.models.execOK(context.Background(), "m4p", "codex -V\n", 0); err == nil {
		t.Fatal("a stale host must be refused")
	}
	if len(r.exec.scripts) != 0 {
		t.Fatalf("nothing may run on a stale host: %q", r.exec.scripts)
	}
}
