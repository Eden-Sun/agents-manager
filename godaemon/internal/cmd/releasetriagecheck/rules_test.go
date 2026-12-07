package releasetriagecheck

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func mustClassify(t *testing.T, kind, text string) Classification {
	t.Helper()
	c, ok := classify(kind, text)
	if !ok {
		t.Fatalf("classify(%q) unsupported", kind)
	}
	return c
}

func TestRulesTomlIsByteIdenticalToTheRustSource(t *testing.T) {
	rust, err := os.ReadFile("../../../../crates/am-base/src/release_triage/rules.toml")
	if err != nil {
		t.Fatal(err)
	}
	if rulesTOML != string(rust) {
		t.Fatal("rules.toml drifted from crates/am-base/src/release_triage/rules.toml; copy it again")
	}
}

func TestRulesTomlParsesAndEveryKindIsKnown(t *testing.T) {
	for _, kind := range []string{"claude", "codex", "agy", "grok"} {
		p, ok := profileFor(kind)
		if !ok {
			t.Fatalf("%s has no profile", kind)
		}
		for _, rs := range [][]rule{p.HardDrop, p.SoftDrop, p.Verbs, p.Kept} {
			for _, r := range rs {
				switch r.Kind {
				case "prefix", "contains", "word", "exact", "flag", "env", "camel":
				default:
					t.Fatalf("rule %s has unknown kind %q", r.Name, r.Kind)
				}
				if r.Name == "" {
					t.Fatal("rule without name")
				}
			}
		}
		for _, r := range p.Kept {
			if r.Category == "" {
				t.Fatalf("kept rule %s without category", r.Name)
			}
		}
	}
	if supported("herdr") {
		t.Fatal("herdr has no profile yet")
	}
}

func TestHardDropBeatsKeptButSoftDropLosesToKept(t *testing.T) {
	hard := mustClassify(t, "claude", "[VSCode] Added a `/config` option for hooks")
	if hard.Bucket != BucketDropped || !reflect.DeepEqual(hard.Rules, []string{"tag-surface"}) {
		t.Fatalf("hard: %+v", hard)
	}
	soft := mustClassify(t, "claude", `Added AGENTS.md support: change it under "Project instructions" in `+"`/config`"+` (not yet on Bedrock, Vertex or Foundry)`)
	if soft.Bucket != BucketKept || !containsString(soft.Categories, "instructions") || !containsString(soft.Categories, "settings") {
		t.Fatalf("soft loses to kept: %+v", soft)
	}
	only := mustClassify(t, "claude", "Improved Bedrock startup time")
	if only.Bucket != BucketDropped || !reflect.DeepEqual(only.Rules, []string{"cloud-provider"}) {
		t.Fatalf("only soft: %+v", only)
	}
}

func TestVerbRuleLosesOnlyToHardDrop(t *testing.T) {
	rem := mustClassify(t, "claude", "Removed the old thing")
	if rem.Bucket != BucketKept || !reflect.DeepEqual(rem.Categories, []string{"behavior-change"}) {
		t.Fatalf("removed: %+v", rem)
	}
	if mustClassify(t, "claude", "Changed Bedrock defaults").Bucket != BucketKept {
		t.Fatal("verb beats soft drop")
	}
	if mustClassify(t, "claude", "Deprecated the gateway flag").Bucket != BucketDropped {
		t.Fatal("verb loses to hard drop")
	}
}

func TestMatchersRespectBoundaries(t *testing.T) {
	if mustClassify(t, "claude", "Fixed a webhook typo").Bucket != BucketUnmatched {
		t.Fatal("hook matches only at a word start")
	}
	if mustClassify(t, "claude", "Fixed hooks firing twice").Bucket != BucketKept {
		t.Fatal("hooks must match")
	}
	if mustClassify(t, "claude", "Improved the Stopped banner").Bucket != BucketUnmatched {
		t.Fatal("Stop must match as a whole word")
	}
	if !hasFlag("Added `--bg` flag") || hasFlag("a --- b") || hasFlag("well-known--x") {
		t.Fatal("flag matcher")
	}
	if !hasEnv("set `CLAUDE_CODE_FOO=1`", []string{"CLAUDE_"}) || hasEnv("CLAUDE_ alone", []string{"CLAUDE_"}) {
		t.Fatal("env matcher")
	}
	if !hasCamelTick("the `customApiKeyResponses` value") || hasCamelTick("the `settings` value") {
		t.Fatal("camel matcher")
	}
	if mustClassify(t, "claude", "Improved rendering of markdown tables").Bucket != BucketUnmatched {
		t.Fatal("unmatched")
	}
}

func TestCodexProfileMirrorsClaude(t *testing.T) {
	k := mustClassify(t, "codex", "The TUI now shows live reasoning summaries in the status row and completion timestamps after successful turns. (#43558)")
	if k.Bucket != BucketKept || !containsString(k.Categories, "tui") {
		t.Fatalf("codex kept: %+v", k)
	}
	for _, text := range []string{
		"Added experimental `/voice` conversations with live transcripts",
		"Added Touch ID verification for MCP requests",
		"Aligned Python SDK and runtime publishing with stable CLI releases",
		"Blocked Windows-process escapes from restricted WSL sandboxes",
		"Amazon Bedrock can now obtain AWS credentials from configured commands",
	} {
		if mustClassify(t, "codex", text).Bucket != BucketDropped {
			t.Fatalf("codex should drop: %s", text)
		}
	}
}

func TestAgyRulesAreConservativeAndTheIssueCandidatesAreFew(t *testing.T) {
	all := sourceSections("agy", fixture(t, "agy_1.4.4-1.4.6.md"))
	want := map[string][3]int{"1.4.6": {3, 8, 0}, "1.4.5": {2, 10, 0}, "1.4.4": {4, 14, 0}}
	kept, total := 0, 0
	for v, w := range want {
		k, u, d := bucketCounts(t, "agy", all, v)
		if [3]int{k, u, d} != w {
			t.Fatalf("agy %s = %v, want %v", v, [3]int{k, u, d}, w)
		}
		kept += k
		total += k + u + d
	}
	if kept != 9 || total != 41 {
		t.Fatalf("kept=%d total=%d, want 9 of 41", kept, total)
	}
	e := entriesOf(t, "agy", all, "1.4.6")
	perm := findPrefix(t, e, "Improved permission prompts")
	if perm.Bucket != BucketKept || !reflect.DeepEqual(perm.Categories, []string{"tui", "subagent"}) {
		t.Fatalf("permission: %+v", perm)
	}
	if findPrefix(t, e, "Improved terminal sandbox").Bucket != BucketUnmatched {
		t.Fatal("sandbox must be unmatched")
	}
}

func TestGrokRulesAreConservativeAndTheIssueCandidatesAreFew(t *testing.T) {
	all := sourceSections("grok", fixture(t, "grok_1.0.67.external.md"))
	want := map[string][3]int{"1.0.67": {2, 3, 0}, "1.0.66": {0, 3, 0}, "1.0.65": {2, 4, 0}, "1.0.64": {5, 14, 0}, "1.0.63": {3, 7, 0}}
	kept, total := 0, 0
	for v, w := range want {
		k, u, d := bucketCounts(t, "grok", all, v)
		if [3]int{k, u, d} != w {
			t.Fatalf("grok %s = %v, want %v", v, [3]int{k, u, d}, w)
		}
		kept += k
		total += k + u + d
	}
	if kept != 12 || total != 43 {
		t.Fatalf("kept=%d total=%d, want 12 of 43", kept, total)
	}
	e := entriesOf(t, "grok", all, "1.0.67")
	hooks := findPrefix(t, e, "**Quitting a session with hooks")
	if hooks.Bucket != BucketKept || !reflect.DeepEqual(hooks.Categories, []string{"hook"}) {
		t.Fatalf("hooks: %+v", hooks)
	}
}

func bucketCounts(t *testing.T, kind string, all []Section, version string) (int, int, int) {
	t.Helper()
	var k, u, d int
	for _, e := range entriesOf(t, kind, all, version) {
		switch e.Bucket {
		case BucketKept:
			k++
		case BucketUnmatched:
			u++
		case BucketDropped:
			d++
		}
	}
	return k, u, d
}

func findPrefix(t *testing.T, es []Entry, prefix string) Entry {
	t.Helper()
	for _, e := range es {
		if strings.HasPrefix(e.Text, prefix) {
			return e
		}
	}
	t.Fatalf("no entry starts with %q", prefix)
	return Entry{}
}
