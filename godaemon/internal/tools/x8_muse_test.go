package tools

import (
	"reflect"
	"strings"
	"testing"
)

func TestMuseProbeScriptUsesTheRustVersionCommand(t *testing.T) {
	for _, want := range []string{
		`for k in claude codex grok agy muse; do`,
		`v=$( MUSE_NO_AUTO_UPDATE=1 "$p" --version 2>/dev/null </dev/null | head -1 | tr -d '\r' )`,
	} {
		if !strings.Contains(ProbeSh, want) {
			t.Fatalf("probe missing %q", want)
		}
	}
}

func TestParseProbeIncludesMuseAndAllFiveCLIKindDefaults(t *testing.T) {
	got := ParseProbe("AM_PATH muse /fake/bin/muse\nAM_VER muse 1.2.3\nAM_LOGIN muse 1\n")
	want := map[string]ToolInfo{
		"claude": {}, "codex": {}, "grok": {}, "agy": {},
		"muse": {Installed: true, Path: strp("/fake/bin/muse"), Version: strp("1.2.3"), LoggedIn: boolp(true)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parsed tools = %#v, want %#v", got, want)
	}
	missing := ParseProbe("AM_PATH muse \nAM_LOGIN muse 0\n")
	if !reflect.DeepEqual(missing["muse"], ToolInfo{}) {
		t.Fatalf("missing muse = %#v", missing["muse"])
	}
}
