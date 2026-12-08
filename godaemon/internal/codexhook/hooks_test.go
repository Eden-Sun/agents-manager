package codexhook

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"
)

const dispatcher = "'/opt/agm/codex-hook.sh'"

func mustParse(t *testing.T, text string) any {
	t.Helper()
	v, err := parseDoc(text)
	if err != nil {
		t.Fatalf("parse %q: %v", text, err)
	}
	return v
}

func assertDoc(t *testing.T, got string, want string) {
	t.Helper()
	if g, w := mustParse(t, got), mustParse(t, want); !reflect.DeepEqual(g, w) {
		t.Fatalf("doc mismatch\n got: %s\nwant: %s", got, want)
	}
}

func TestTrustHashMatchesCodex0169CurrentHash(t *testing.T) {
	got := TrustHash(stopTrustEvent, "/tmp/claude-1000/stopexp.YmY3/collect.sh")
	want := "sha256:1c7ccd958319119de4fa7b5568141442f18cff574b79306ad7d89f620dae251f"
	if got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestTrustHashIsCompactSerdeStyleDigest(t *testing.T) {
	const compact = "{\"event_name\":\"stop\",\"hooks\":[{\"async\":false,\"command\":\"a&b<c>\u2028\u2029\",\"timeout\":5,\"type\":\"command\"}]}"
	sum := sha256.Sum256([]byte(compact))
	want := "sha256:" + hex.EncodeToString(sum[:])
	if got := TrustHash(stopTrustEvent, "a&b<c>\u2028\u2029"); got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestMergeEmptyAndAppendNestedShape(t *testing.T) {
	out, err := MergeHooksJSON("", dispatcher)
	if err != nil {
		t.Fatal(err)
	}
	if out.GroupIndex != 0 || out.MergedJSON == nil {
		t.Fatalf("empty file must be written at index 0: %+v", out)
	}
	assertDoc(t, *out.MergedJSON, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"'/opt/agm/codex-hook.sh'","timeout":5}]}]}}`)

	again, err := MergeHooksJSON(*out.MergedJSON, dispatcher)
	if err != nil {
		t.Fatal(err)
	}
	if again.GroupIndex != 0 || again.MergedJSON != nil {
		t.Fatalf("already canonical must be a no-op: %+v", again)
	}
}

func TestMergePreservesExistingKeysAndGroups(t *testing.T) {
	existing := `{
  "description": "User custom config",
  "herdr": {"version": 1},
  "hooks": {
    "SessionStart": [{"hooks": [{"type": "command", "command": "bash '/home/ubuntu/.codex/herdr-agent-state.sh' session", "timeout": 10}]}],
    "Stop": [{"hooks": [{"type": "command", "command": "/bin/other-stop.sh", "timeout": 10}]}]
  }
}`
	out, err := MergeHooksJSON(existing, "'/opt/agm/codex-hook.sh'")
	if err != nil {
		t.Fatal(err)
	}
	if out.GroupIndex != 1 || out.MergedJSON == nil {
		t.Fatalf("want appended at index 1: %+v", out)
	}
	assertDoc(t, *out.MergedJSON, `{
  "description": "User custom config",
  "herdr": {"version": 1},
  "hooks": {
    "SessionStart": [{"hooks": [{"type": "command", "command": "bash '/home/ubuntu/.codex/herdr-agent-state.sh' session", "timeout": 10}]}],
    "Stop": [
      {"hooks": [{"type": "command", "command": "/bin/other-stop.sh", "timeout": 10}]},
      {"hooks": [{"type": "command", "command": "'/opt/agm/codex-hook.sh'", "timeout": 5}]}
    ]
  }
}`)
}

func TestMergeNonCanonicalOrAmbiguousFails(t *testing.T) {
	cases := map[string]string{
		"timeout differs": `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"'/opt/agm/codex-hook.sh'","timeout":10}]}]}}`,
		"extra field":     `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"'/opt/agm/codex-hook.sh'","timeout":5,"async":true}]}]}}`,
		"ambiguous":       `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"'/opt/agm/codex-hook.sh'","timeout":5}]},{"hooks":[{"type":"command","command":"'/opt/agm/codex-hook.sh'","timeout":5}]}]}}`,
		"float timeout":   `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"'/opt/agm/codex-hook.sh'","timeout":5.0}]}]}}`,
	}
	for name, text := range cases {
		if _, err := MergeHooksJSON(text, dispatcher); err == nil {
			t.Fatalf("%s: want error", name)
		}
	}
}

func TestMergeRejectsBadShapes(t *testing.T) {
	cases := []string{
		"NOT_JSON",
		`{"a":1} trailing`,
		`[]`,
		`{"hooks":null}`,
		`{"hooks":{"Stop":{}}}`,
		`{"hooks":[]}`,
	}
	for _, text := range cases {
		if _, err := MergeHooksJSON(text, dispatcher); err == nil {
			t.Fatalf("want error for %q", text)
		}
	}
}

func TestObservationEventsPreserveUserHooksAndRemoveOnlyOurs(t *testing.T) {
	input := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"user"}]}],"UserPromptSubmit":[]}}`
	added, positions, err := ObservationMerge(input, "ours")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(positions, []int{1, 0}) {
		t.Fatalf("positions %v", positions)
	}
	value := mustParse(t, added).(map[string]any)
	hooks := value["hooks"].(map[string]any)
	if got := hooks["SessionStart"].([]any)[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"]; got != "user" {
		t.Fatalf("user hook lost: %v", got)
	}
	if got := hooks["UserPromptSubmit"].([]any)[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"]; got != "ours" {
		t.Fatalf("our hook missing: %v", got)
	}
	if got := StateKey("/x/hooks.json", "session_start", positions[0]); got != "/x/hooks.json:session_start:1:0" {
		t.Fatalf("state key %s", got)
	}
	if got := StateKey("/x/hooks.json", "user_prompt_submit", positions[1]); got != "/x/hooks.json:user_prompt_submit:0:0" {
		t.Fatalf("state key %s", got)
	}

	removed, found, err := ObservationRemove(added, "ours")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(found, []ObservedSlot{{Event: "session_start", Index: 1}, {Event: "user_prompt_submit", Index: 0}}) {
		t.Fatalf("found %+v", found)
	}
	assertDoc(t, removed, `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"user"}]}],"UserPromptSubmit":[]}}`)
}

func TestObservationRemoveKeepsLaterGroupIndexes(t *testing.T) {
	input := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"'/opt/agm/codex-hook.sh'","timeout":5}]},{"hooks":[{"type":"command","command":"user"}]}]}}`
	removed, found, err := ObservationRemove(input, dispatcher)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(found, []ObservedSlot{{Event: "session_start", Index: 0}}) {
		t.Fatalf("found %+v", found)
	}
	assertDoc(t, removed, `{"hooks":{"SessionStart":[{"hooks":[]},{"hooks":[{"type":"command","command":"user"}]}]}}`)
}

func TestObservationRemoveNothingToDo(t *testing.T) {
	for _, text := range []string{"", "  \n", `{}`, `{"hooks":[]}`} {
		removed, found, err := ObservationRemove(text, dispatcher)
		if err != nil || removed != "" || len(found) != 0 {
			t.Fatalf("%q: removed=%q found=%v err=%v", text, removed, found, err)
		}
	}
}

func TestObservationMismatchesAreRejected(t *testing.T) {
	modified := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"ours","timeout":6}]}]}}`
	if _, _, err := ObservationMerge(modified, "ours"); err == nil {
		t.Fatal("merge must reject a modified handler")
	}
	if _, _, err := ObservationRemove(modified, "ours"); err == nil {
		t.Fatal("remove must reject a modified handler")
	}
	hooks, positions, err := ObservationMerge("{}", "ours")
	if err != nil {
		t.Fatal(err)
	}
	if err := ObservationExistingTrust(hooks, "", "/x/hooks.json", "ours", positions); err == nil {
		t.Fatal("untrusted existing observation hook must be rejected")
	}
}

func TestObservationExistingTrustAcceptsRecordedHash(t *testing.T) {
	hooks, positions, err := ObservationMerge("{}", "ours")
	if err != nil {
		t.Fatal(err)
	}
	config := "[hooks.state.\"/x/hooks.json:session_start:0:0\"]\ntrusted_hash = \"" + TrustHash("session_start", "ours") + "\"\n" +
		"[hooks.state.\"/x/hooks.json:user_prompt_submit:0:0\"]\ntrusted_hash = \"" + TrustHash("user_prompt_submit", "ours") + "\"\n"
	if err := ObservationExistingTrust(hooks, config, "/x/hooks.json", "ours", positions); err != nil {
		t.Fatalf("recorded trust rejected: %v", err)
	}
	stale := strings.Replace(config, TrustHash("user_prompt_submit", "ours"), "sha256:stale", 1)
	if err := ObservationExistingTrust(hooks, stale, "/x/hooks.json", "ours", positions); err == nil {
		t.Fatal("stale trust hash must be rejected")
	}
}

func TestStopHookStatusCoversEveryState(t *testing.T) {
	const path = "/home/u/.codex/hooks.json"
	empty := `{}`
	installed := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"'/opt/agm/codex-hook.sh'","timeout":5}]}]}}`
	key := StateKey(path, "stop", 0)
	trusted := "[hooks.state.\"" + key + "\"]\ntrusted_hash = \"" + TrustHash("stop", dispatcher) + "\"\n"
	mismatch := "[hooks.state.\"" + key + "\"]\ntrusted_hash = \"sha256:other\"\n"

	cases := []struct {
		name   string
		hooks  string
		config string
		want   StopHookStatus
		index  int
	}{
		{"not installed", empty, "", StopNotInstalled, -1},
		{"untrusted", installed, "", StopUntrusted, 0},
		{"unparseable config reads as untrusted", installed, "[[[", StopUntrusted, 0},
		{"hash mismatch", installed, mismatch, StopHashMismatch, 0},
		{"trusted", installed, trusted, StopTrusted, 0},
	}
	for _, c := range cases {
		got, idx, err := StopHookStatusIn(c.hooks, c.config, path, dispatcher)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want || idx != c.index {
			t.Fatalf("%s: got %s/%d want %s/%d", c.name, got, idx, c.want, c.index)
		}
	}
	if _, _, err := StopHookStatusIn(`{"hooks":{"Stop":{}}}`, "", path, dispatcher); err == nil {
		t.Fatal("unparseable hooks.json must be an error")
	}
}

func TestRecordedTrustedHashReadsOnlyTheNamedKey(t *testing.T) {
	config := "[hooks.state.\"a\"]\ntrusted_hash = \"sha256:aa\"\n[hooks.state.\"b\"]\ntrusted_hash = 7\n"
	if h, ok := RecordedTrustedHash(config, "a"); !ok || h != "sha256:aa" {
		t.Fatalf("a: %q %v", h, ok)
	}
	if _, ok := RecordedTrustedHash(config, "b"); ok {
		t.Fatal("non-string trusted_hash must read as absent")
	}
	if _, ok := RecordedTrustedHash(config, "c"); ok {
		t.Fatal("missing key must read as absent")
	}
}
