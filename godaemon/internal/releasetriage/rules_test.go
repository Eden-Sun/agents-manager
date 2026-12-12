package releasetriage

import (
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

func mustClassify(t *testing.T, kind, text string) classification {
	t.Helper()
	c, ok := classify(kind, text)
	if !ok {
		t.Fatalf("classify(%q) unsupported", kind)
	}
	return c
}

func TestRulesTomlIsByteIdenticalToTheRustSource(t *testing.T) {
	rust, err := os.ReadFile("../../../crates/am-base/src/release_triage/rules.toml")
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
	if triageledger.Supported("herdr") {
		t.Fatal("herdr has no profile yet")
	}
}

func TestHardDropBeatsKeptButSoftDropLosesToKept(t *testing.T) {
	hard := mustClassify(t, "claude", "[VSCode] Added a `/config` option for hooks")
	if hard.bucket != triageledger.BucketDropped || !reflect.DeepEqual(hard.rules, []string{"tag-surface"}) {
		t.Fatalf("hard: %+v", hard)
	}
	soft := mustClassify(t, "claude", `Added AGENTS.md support: change it under "Project instructions" in `+"`/config`"+` (not yet on Bedrock, Vertex or Foundry)`)
	if soft.bucket != triageledger.BucketKept || !slices.Contains(soft.categories, "instructions") || !slices.Contains(soft.categories, "settings") {
		t.Fatalf("soft loses to kept: %+v", soft)
	}
	only := mustClassify(t, "claude", "Improved Bedrock startup time")
	if only.bucket != triageledger.BucketDropped || !reflect.DeepEqual(only.rules, []string{"cloud-provider"}) {
		t.Fatalf("only soft: %+v", only)
	}
}

func TestVerbRuleLosesOnlyToHardDrop(t *testing.T) {
	rem := mustClassify(t, "claude", "Removed the old thing")
	if rem.bucket != triageledger.BucketKept || !reflect.DeepEqual(rem.categories, []string{"behavior-change"}) {
		t.Fatalf("removed: %+v", rem)
	}
	if mustClassify(t, "claude", "Changed Bedrock defaults").bucket != triageledger.BucketKept {
		t.Fatal("verb beats soft drop")
	}
	if mustClassify(t, "claude", "Deprecated the gateway flag").bucket != triageledger.BucketDropped {
		t.Fatal("verb loses to hard drop")
	}
}

func TestMatchersRespectBoundaries(t *testing.T) {
	if mustClassify(t, "claude", "Fixed a webhook typo").bucket != bucketUnmatched {
		t.Fatal("hook matches only at a word start")
	}
	if mustClassify(t, "claude", "Fixed hooks firing twice").bucket != triageledger.BucketKept {
		t.Fatal("hooks must match")
	}
	if mustClassify(t, "claude", "Improved the Stopped banner").bucket != bucketUnmatched {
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
	if mustClassify(t, "claude", "Improved rendering of markdown tables").bucket != bucketUnmatched {
		t.Fatal("unmatched")
	}
}

func TestCodexProfileMirrorsClaude(t *testing.T) {
	k := mustClassify(t, "codex", "The TUI now shows live reasoning summaries in the status row and completion timestamps after successful turns. (#43558)")
	if k.bucket != triageledger.BucketKept || !slices.Contains(k.categories, "tui") {
		t.Fatalf("codex kept: %+v", k)
	}
	for _, text := range []string{
		"Added experimental `/voice` conversations with live transcripts",
		"Added Touch ID verification for MCP requests",
		"Aligned Python SDK and runtime publishing with stable CLI releases",
		"Blocked Windows-process escapes from restricted WSL sandboxes",
		"Amazon Bedrock can now obtain AWS credentials from configured commands",
	} {
		if mustClassify(t, "codex", text).bucket != triageledger.BucketDropped {
			t.Fatalf("codex should drop: %s", text)
		}
	}
}

func TestEntrySplittingJoinsContinuationsAndStopsAtBlankOrHeading(t *testing.T) {
	body := "intro line\n- first\n  wraps here\n  - nested\n\n  orphan after blank\n- second\n## New Features\n- third   spaced"
	want := []string{"first wraps here - nested", "second", "third spaced"}
	if got := splitEntryTexts(body); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestEntryIDNormalizesWhitespaceAndIncludesTheKind(t *testing.T) {
	if entryID("claude", "2.1.277", "  a   b\n c ") != entryID("claude", "2.1.277", "a b c") {
		t.Fatal("whitespace must normalize before hashing")
	}
	if entryID("claude", "2.1.277", "a") == entryID("codex", "2.1.277", "a") {
		t.Fatal("kind must be part of the id")
	}
}
