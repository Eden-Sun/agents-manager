package live_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func migration(screen string) bool { return tuiprompts.IsCodexModelMigrationPrompt(screen) }

func picker(screen string) bool { return live.PickerOpen(screen, migration) }

func rt(model, effort string, fast bool) live.CodexRuntime {
	return live.CodexRuntime{Model: model, Effort: effort, Fast: fast}
}

func settings(model, effort string, fast bool) live.Settings {
	return live.Settings{Model: model, Effort: effort, Fast: fast}
}

const statusPane = `╭─────────────────────────────────────────────────────────╮
│ >_ OpenAI Codex (v0.153.4)                              │
│                                                         │
│ model:       gpt-5.6-luna max   fast   /model to change │
│ directory:   /tmp                                       │
╰─────────────────────────────────────────────────────────╯

› Ask Codex to do anything

  gpt-5.6-sol high fast · /tmp · Context 0% used · 5h 82% left · weekly 73% left
`

const modelMenu = `  Select Model and Effort
  Access legacy models by running codex -m <model_name> or in your config.toml

  1. gpt-6-astra (default)   Our most capable model for complex, demanding work.
  2. gpt-5.6-sol             Reliable agentic workhorse for everyday tasks.
  3. gpt-5.6-terra           Balanced agentic coding model for everyday work.
› 4. gpt-5.6-luna (current)  Fast and affordable agentic coding model.
  5. gpt-5.5                 Proven previous-generation model for coding and general work.

  Press enter to confirm or esc to go back
`

const effortMenu = `  Select Reasoning Level for gpt-5.6-sol

› 1. Low (default)    Fast responses with lighter reasoning
  2. Medium           Balances speed and reasoning depth for everyday tasks
  3. High             Greater reasoning depth for complex problems
  4. Extra high       Extra high reasoning depth for complex problems
  5. More reasoning…  Max and Ultra consume usage limits faster

  Press enter to confirm or esc to go back
`

const composerIdle = `─ Worked for 1m 17s ────────────────────────────────────

• Model changed to gpt-6-astra high

› Ask Codex to do anything

  gpt-6-astra high · ~/project/agents-manager · Context 44% used · 5h 10% left
`

const menu0154Model = `  Select Model and Effort
  Access legacy models by running codex -m <model_name> or in your config.toml

› 1. gpt-6-astra (current)  Our most capable model for complex, demanding work.
  2. gpt-5.6-sol            Reliable agentic workhorse for everyday tasks.
  3. gpt-5.6-terra          Balanced agentic coding model for everyday work.
  4. gpt-5.6-luna           Fast and affordable agentic coding model.
  5. gpt-5.5                Proven previous-generation model for coding and general work.

  Press enter to confirm or esc to go back
`

const menu0154Effort = `  Select Reasoning Level for gpt-6-astra

  1. Low (default)    Fast responses with lighter reasoning
  2. Medium           Balances speed and reasoning depth for everyday tasks
› 3. High (current)   Greater reasoning depth for complex problems
  4. Extra high       Extra high reasoning depth for complex problems
  5. More reasoning…  Max and Ultra consume usage limits faster

  Press enter to confirm or esc to go back
`

func TestSafetyRecoursePickerBlocksTyping(t *testing.T) {
	p := fixture(t, "codex-upstream-safety-recourse-picker.txt")
	if !picker(p) {
		t.Fatalf("safety recourse picker should block typing:\n%s", p)
	}
	if picker("  Ask me\n\n› Ask Codex to do anything\n") {
		t.Fatal("idle composer is not a picker")
	}
	wrapped := strings.Replace(p, "  enter select · esc back", "  enter select ·\n  esc back", 1)
	if !picker(wrapped) {
		t.Fatalf("wrapped footer should keep the picker open:\n%s", wrapped)
	}
	if picker("Choosing a rewrite sends it in a new chat.\n› Ask Codex to do anything\n") {
		t.Fatal("the sentence alone, without the menu, is not a picker")
	}
}

func TestPlanFastTogglesOnlyWhenTheTierIsKnownToBeWrong(t *testing.T) {
	cases := []struct {
		name  string
		known bool
		now   bool
		want  bool
		plan  live.FastPlan
	}{
		{"already on", true, true, true, live.FastKeep},
		{"already off", true, false, false, live.FastKeep},
		{"off, want on", true, false, true, live.FastToggle},
		{"on, want off", true, true, false, live.FastToggle},
		{"unknown start", false, false, true, live.FastToggleThenCheck},
	}
	for _, c := range cases {
		if got := live.PlanFast(c.known, c.now, c.want); got != c.plan {
			t.Errorf("%s: PlanFast(%v, %v, %v) = %v, want %v", c.name, c.known, c.now, c.want, got, c.plan)
		}
	}
}

func TestAnUnknownStartTogglesBackOnlyWhenTheFirstToggleWentTheWrongWay(t *testing.T) {
	if live.NeedsSecondToggle(true, true, true) {
		t.Fatal("first toggle landed on the wanted tier")
	}
	if !live.NeedsSecondToggle(true, false, true) {
		t.Fatal("it started on; one toggle turned it off, so toggle back")
	}
	if live.NeedsSecondToggle(false, false, true) {
		t.Fatal("unreadable tier must not trigger another toggle; read-back verifies")
	}
}

func TestQuotedStatusLineAboveTheViewportTailIsNotTheRuntime(t *testing.T) {
	screen := "  gpt-6-luna max · /tmp · Context 90% used\n" + strings.Repeat("  the model mentioned Context once\n", 8) +
		"  gpt-6.1-sol high · /tmp · Context 3% used\n"
	got, ok := live.ParseStatusLine(screen)
	if !ok || got.Model != "gpt-6.1-sol" || got.Effort != "high" {
		t.Fatalf("bottom status line is the runtime, got %+v ok=%v", got, ok)
	}
}

func TestWrappedStatusLineStillReadsModelAndEffort(t *testing.T) {
	got, ok := live.ParseStatusLine("  gpt-6-luna max · /tmp ·\n  Context 3% used · 5h 90% left\n")
	if !ok || got != rt("gpt-6-luna", "max", false) {
		t.Fatalf("wrapped status line: got %+v ok=%v", got, ok)
	}
}

func TestStrayLeadingDotRowDoesNotHideTheRealStatusLine(t *testing.T) {
	got, ok := live.ParseStatusLine("  · Context notes: see docs\n\n  gpt-5.6-sol high · /tmp · Context 3% used\n")
	if !ok || got.Model != "gpt-5.6-sol" || got.Effort != "high" {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
}

func TestOneshotSupportedOnlyForSeenCodexAtOrAbove0164(t *testing.T) {
	for _, c := range []struct {
		v  string
		ok bool
	}{
		{"", false},
		{"0.163.9", false},
		{"0.164", false},
		{"0.164.0-alpha.1", false},
		{"0.164.0", true},
		{"0.164.1", true},
		{"0.165.0", true},
		{"1.0.0", true},
	} {
		if got := live.OneshotSupported(c.v); got != c.ok {
			t.Errorf("OneshotSupported(%q) = %v, want %v", c.v, got, c.ok)
		}
	}
}

func TestStatusLineWithSessionTopicOrTruncatedTopicParsesRuntime(t *testing.T) {
	cases := []struct {
		name, screen string
		want         live.CodexRuntime
	}{
		{"topic", "• Compacting context (7s • esc to interrupt)\n  └ Making room to continue.\n\n› Ask Codex to do anything\n\n  GPT-6-Luna max fast · ~/project/agents-manager · 修正主力 cache 冷 context 規則\n  ? for shortcuts                                                                                                                                                                          ⚠ 2 warnings · f2 to view\n", rt("gpt-6-luna", "max", true)},
		{"truncated", "› Ask Codex to do anything\n\n  GPT-6-Luna max fast · ~/project/agents-manager · …\n", rt("gpt-6-luna", "max", true)},
		{"fast off", "› Ask Codex to do anything\n\n  GPT-6-Luna max · ~/project/agents-manager · 修正主力 cache 冷 context 規則\n", rt("gpt-6-luna", "max", false)},
		{"model switched", "› Ask Codex to do anything\n\n  gpt-5.6-sol medium fast · ~/project/agents-manager · 修正主力 cache 冷 context 規則\n", rt("gpt-5.6-sol", "medium", true)},
		{"wrapped topic", "  GPT-6-Luna max fast · ~/project/agents-manager ·\n  修正主力 cache 冷 context 規則\n", rt("gpt-6-luna", "max", true)},
	}
	for _, c := range cases {
		got, ok := live.ParseStatusLine(c.screen)
		if !ok || got != c.want {
			t.Errorf("%s: got %+v ok=%v, want %+v", c.name, got, ok, c.want)
		}
	}
}

const statusFixture = `╭─────────────────────────────────────────────────────────╮
│ >_ OpenAI Codex (v0.153.4)                              │
│                                                         │
│ model:       gpt-5.6-luna max   fast   /model to change │
│ directory:   /tmp                                       │
╰─────────────────────────────────────────────────────────╯

› Ask Codex to do anything

  gpt-5.6-sol high fast · /tmp · Context 0% used · 5h 82% left · weekly 73% left
`

func TestStatusLineIsWhatCodexIsReallyOn(t *testing.T) {
	got, ok := live.ParseStatusLine(statusFixture)
	if !ok || got != rt("gpt-5.6-sol", "high", true) {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
	off, ok := live.ParseStatusLine("  gpt-5.6-sol high · /tmp · Context 0% used · 5h 82% left\n")
	if !ok || off.Fast {
		t.Fatalf("fast must read off: %+v ok=%v", off, ok)
	}
	bare, ok := live.ParseStatusLine("  gpt-5.5 · /tmp · Context 3% used\n")
	if !ok || bare.Effort != "" {
		t.Fatalf("no effort word means unknown: %+v ok=%v", bare, ok)
	}
	if _, ok := live.ParseStatusLine("› Ask Codex to do anything\n"); ok {
		t.Fatal("composer alone is not a status line")
	}
}

func TestPickerRowsAreMatchedByTextNotByPosition(t *testing.T) {
	expect := func(screen, needle string, want int, wantOK bool) {
		t.Helper()
		got, ok := live.PickerNumber(screen, needle)
		if ok != wantOK || (wantOK && got != want) {
			t.Errorf("PickerNumber(%q) = %d,%v; want %d,%v", needle, got, ok, want, wantOK)
		}
	}
	expect(modelMenu, "gpt-5.6-sol", 2, true)
	expect(modelMenu, "(current)", 4, true)
	expect(effortMenu, "Extra high", 4, true)
	expect(effortMenu, "(default)", 1, true)
	expect(effortMenu, "More reasoning…", 5, true)
	expect(effortMenu, "Max", 0, false)
	expect(effortMenu, "Ultra", 0, false)
	expect(modelMenu, "gpt-4", 0, false)
}

func TestPickerRowsMatchTheWholeNameNotAPrefix(t *testing.T) {
	const prefixed = `  Select Model and Effort

› 1. gpt-6-sol-preview (current)  Preview build.
  2. gpt-6-sol                    Reliable agentic workhorse.
  3. gpt-5.5-mini                 Cheaper.
  4. gpt-5.5                      Proven previous-generation model.

  Press enter to confirm or esc to go back
`
	expect := func(screen, needle string, want int, wantOK bool) {
		t.Helper()
		got, ok := live.PickerNumber(screen, needle)
		if ok != wantOK || (wantOK && got != want) {
			t.Errorf("PickerNumber(%q) = %d,%v; want %d,%v", needle, got, ok, want, wantOK)
		}
	}
	expect(prefixed, "gpt-6-sol", 2, true)
	expect(prefixed, "gpt-5.5", 4, true)
	expect(prefixed, "gpt-6-sol-preview", 1, true)
	expect(prefixed, "(current)", 1, true)
	expect(prefixed, "gpt-6", 0, false)
	expect(prefixed, "sol", 0, false)
	const ambiguous = `  Select Model and Effort

  1. gpt-5.5     First duplicate
  2. gpt-5.5     Second duplicate

  Press enter to confirm or esc to go back
`
	expect(ambiguous, "gpt-5.5", 0, false)
	const levels = `  Select Reasoning Level for gpt-6-sol

  1. Higher (default)  Hypothetical level listed first
  2. High              Greater reasoning depth
  3. Extra high        Extra high reasoning depth

  Press enter to confirm or esc to go back
`
	expect(levels, "High", 2, true)
	expect(levels, "Extra high", 3, true)
	expect(levels, "(default)", 1, true)
	expect(levels, "Extra", 0, false)
}

func TestCodex0157RateLimitSwitchIsAPickerNotAStatusLine(t *testing.T) {
	screen := fixture(t, "codex-0.157-rate-limit-switch.txt")
	if !picker(screen) {
		t.Fatal("rate limit switch is a choice screen")
	}
	if _, ok := live.ParseStatusLine(screen); ok {
		t.Fatal("the choice screen has no status line")
	}
}

func TestNumericChoiceRequiresTheTargetRowInALivePicker(t *testing.T) {
	if !live.PickerChoiceMatches(modelMenu, "gpt-5.6-sol", 2, migration) {
		t.Fatal("the target row in a live picker is selectable")
	}
	if live.PickerChoiceMatches(modelMenu, "gpt-5.6-sol", 3, migration) {
		t.Fatal("a different row is not the target")
	}
	if live.PickerChoiceMatches(composerIdle, "gpt-5.6-sol", 2, migration) {
		t.Fatal("a stale selection cannot target the composer")
	}
}

func TestPaneShowingAPickerIsNotReadyForText(t *testing.T) {
	if !picker(modelMenu) || !picker(effortMenu) {
		t.Fatal("model and effort menus are pickers")
	}
	if !picker("  Press enter to confirm or esc to go back\n") {
		t.Fatal("the footer alone still counts as a picker")
	}
	if picker(composerIdle) || picker(statusPane) || picker("") {
		t.Fatal("composer, status and empty panes are not pickers")
	}
	quoted := "• Ran herdr agent read child\n  └\n      Select Reasoning Level for GPT-6-Luna\n      Press enter to confirm or esc to go back\n" + composerIdle
	if picker(quoted) {
		t.Fatal("a quoted menu above the composer is conversation, not a picker")
	}
	if !picker(composerIdle + "\n" + effortMenu) {
		t.Fatal("a menu drawn under the composer is a live picker")
	}
	if !live.TranscriptBrowserOpen("• Ran herdr agent list\n\nBrowsing transcript · ↑↓/jk scroll · ←→/hl prompts · ^t details · ↵ rewind · esc back\n") {
		t.Fatal("transcript browser footer is recognised")
	}
	if live.TranscriptBrowserOpen("Browsing transcript · esc back 是 codex 的瀏覽模式\n› Ask Codex to do anything\n") {
		t.Fatal("only the last line counts")
	}
	if live.TranscriptBrowserOpen(composerIdle) {
		t.Fatal("idle composer is not the transcript browser")
	}
}

func TestEffortLabelsMatchTheMenuCodexDraws(t *testing.T) {
	if live.EffortMenuLabel("xhigh") != "Extra high" || live.EffortMenuLabel("high") != "High" {
		t.Fatal("labels changed")
	}
	if !live.IsNestedEffort("max") || !live.IsNestedEffort("ultra") || live.IsNestedEffort("xhigh") {
		t.Fatal("max and ultra live behind More reasoning")
	}
}

func TestMenus0154ReadTheWayTheDriverExpects(t *testing.T) {
	if !strings.Contains(menu0154Model, "Select Model") || !strings.Contains(menu0154Effort, "Select Reasoning Level") {
		t.Fatal("the judge words of both menus")
	}
	expect := func(screen, needle string, want int) {
		t.Helper()
		if got, ok := live.PickerNumber(screen, needle); !ok || got != want {
			t.Errorf("PickerNumber(%q) = %d,%v; want %d", needle, got, ok, want)
		}
	}
	expect(menu0154Model, "gpt-6-astra", 1)
	expect(menu0154Model, "(current)", 1)
	expect(menu0154Model, "gpt-5.6-luna", 4)
	expect(menu0154Effort, live.EffortMenuLabel("low"), 1)
	expect(menu0154Effort, live.EffortMenuLabel("medium"), 2)
	expect(menu0154Effort, live.EffortMenuLabel("high"), 3)
	expect(menu0154Effort, live.EffortMenuLabel("xhigh"), 4)
	expect(menu0154Effort, "More reasoning…", 5)
	if _, ok := live.PickerNumber(menu0154Effort, live.EffortMenuLabel("max")); ok {
		t.Fatal("max lives one level deeper")
	}
	expect(menu0154Effort, "(default)", 1)
}

func TestMenus0162PrintDisplayNamesThatMatchIDsWithoutCase(t *testing.T) {
	const menu = `  Select Model and Effort

› 1. GPT-6.1-Sol (current)  Latest workhorse model for coding and everyday work.
  2. GPT-6-Luna             Fast and affordable model for easier tasks.

  enter select · esc back
`
	if !picker(menu) {
		t.Fatal("the menu is a picker")
	}
	expect := func(needle string, want int, wantOK bool) {
		t.Helper()
		got, ok := live.PickerNumber(menu, needle)
		if ok != wantOK || (wantOK && got != want) {
			t.Errorf("PickerNumber(%q) = %d,%v; want %d,%v", needle, got, ok, want, wantOK)
		}
	}
	expect("gpt-6-luna", 2, true)
	expect("gpt-6.1-sol", 1, true)
	expect("(current)", 1, true)
	expect("gpt-6", 0, false)
}

func TestDisplayCasedModelIsReadAsTheID(t *testing.T) {
	got, ok := live.ParseStatusLine("  GPT-6-Luna max fast · /tmp · Context 43% used · 5h 12% left\n")
	if !ok || got != rt("gpt-6-luna", "max", true) {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
}

func TestReadbackIgnoresModelCaseButNotADifferentModel(t *testing.T) {
	want := settings("gpt-6-luna", "max", true)
	seen := func(model string, fast bool) live.CodexRuntime { return rt(model, "max", fast) }
	if err := live.Verify(seen("GPT-6-Luna", true), want, []string{"fast"}); err != nil {
		t.Fatalf("case-only model difference must pass: %v", err)
	}
	if err := live.Verify(seen("gpt-6-sol", true), want, []string{"fast"}); err != live.ReasonReadbackModel {
		t.Fatalf("different model: got %v", err)
	}
	if err := live.Verify(seen("gpt-6-luna", false), want, []string{"fast"}); err != live.ReasonReadbackFast {
		t.Fatalf("fast mismatch: got %v", err)
	}
	if err := live.Verify(seen("gpt-6-luna", false), want, []string{"model"}); err != nil {
		t.Fatalf("fast is not compared unless requested: %v", err)
	}
	if err := live.Verify(rt("gpt-6-luna", "high", true), want, []string{"fast"}); err != live.ReasonReadbackEffort {
		t.Fatalf("effort mismatch: got %v", err)
	}
}

func TestTurnIsOnlyTypedIntoWithEmptyComposerAndNoPicker(t *testing.T) {
	working := fixture(t, "codex-0.155-working.ansi")
	draft := fixture(t, "codex-0.155-draft.ansi")
	migrationScreen := fixture(t, "codex-0.157-model-migration.txt")
	if live.BusyFastBlocked(working, working, migration) {
		t.Fatal("working turn with a grey placeholder composer is fine")
	}
	if !live.BusyFastBlocked(draft, draft, migration) {
		t.Fatal("a user draft must block: /fast would be sent with it")
	}
	if !live.BusyFastBlocked(migrationScreen, working, migration) {
		t.Fatal("an open choice screen blocks")
	}
	if !live.BusyFastBlocked(working, "gpt-6-luna max · /tmp · Context 1% used\n", migration) {
		t.Fatal("an unreadable composer blocks")
	}
}

func TestReal1671SnapshotStillReadsRuntime(t *testing.T) {
	var v struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(fixture(t, "codex-1671-model-row-with-warning.json")), &v); err != nil {
		t.Fatal(err)
	}
	got, ok := live.ParseStatusLine(v.Text)
	if !ok || got != rt("gpt-6.1-sol", "high", false) {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
}

func TestPermissionApprovalOpenNeedsEveryPart(t *testing.T) {
	const approval = `  Would you like to run the following command?

  Reason: write the file
  Environment: sandbox

  $ touch x

› 1. Yes, proceed (y)
  2. No, and tell Codex what to do differently (esc)
`
	if !live.PermissionApprovalOpen(approval) {
		t.Fatal("a complete approval modal is open")
	}
	if live.PermissionApprovalOpen(strings.Replace(approval, "  Reason: write the file\n", "", 1)) {
		t.Fatal("the modal needs its reason line")
	}
	if live.PermissionApprovalOpen(composerIdle) {
		t.Fatal("the composer is not an approval")
	}
}

func TestEffortFollowFor(t *testing.T) {
	cases := []struct {
		name      string
		seen, prv string
		action    live.EffortAction
		value     string
	}{
		{"known to default clears the child effort", live.CLIDefaultEffort, "high", live.EffortClear, ""},
		{"unknown to default keeps it", live.CLIDefaultEffort, "", live.EffortKeep, ""},
		{"default to default keeps it", live.CLIDefaultEffort, live.CLIDefaultEffort, live.EffortKeep, ""},
		{"a concrete change follows", "high", "low", live.EffortSet, "high"},
		{"first concrete value follows", "high", "", live.EffortSet, "high"},
		{"unchanged keeps", "high", "high", live.EffortKeep, ""},
		{"unreadable keeps", "", "high", live.EffortKeep, ""},
	}
	for _, c := range cases {
		action, value := live.EffortFollowFor(c.seen, c.prv)
		if action != c.action || value != c.value {
			t.Errorf("%s: got %v %q, want %v %q", c.name, action, value, c.action, c.value)
		}
	}
}

func TestOneshotModelCommandNamesSpeedAndConcreteEffort(t *testing.T) {
	cases := []struct {
		name   string
		bot    live.Settings
		fields []string
		defEff string
		line   string
		effort string
		err    error
	}{
		{"model and effort", settings("gpt-6.1-sol", "high", true), []string{"model", "effort", "fast"}, "", "/model gpt-6.1-sol --reasoning=high --speed=priority", "high", nil},
		{"unset effort uses the model default", settings("gpt-6.1-sol", "default", false), []string{"model", "effort"}, "Medium", "/model gpt-6.1-sol --reasoning=medium --speed=standard", "medium", nil},
		{"unset effort without a default is the menu", settings("gpt-6.1-sol", "", false), []string{"effort"}, "", "", "", live.ReasonOneshotNoDefault},
		{"no model keeps the current one", settings("", "low", false), []string{"effort"}, "", "/model --reasoning=low --speed=standard", "low", nil},
		{"fast-only change still names the speed", settings("gpt-6.1-sol", "high", true), []string{"fast"}, "", "/model --speed=priority", "", nil},
		{"model with a space is refused", settings("gpt 6", "high", false), []string{"model"}, "", "", "", live.ReasonOneshotBadModel},
		{"unknown effort is refused", settings("gpt-6.1-sol", "bogus", false), []string{"effort"}, "", "", "", live.ReasonOneshotBadEffort},
	}
	for _, c := range cases {
		line, effort, err := live.OneshotModelCommand(c.bot, c.fields, c.defEff)
		if err != c.err || (c.err == nil && (line != c.line || effort != c.effort)) {
			t.Errorf("%s: got %q %q %v, want %q %q %v", c.name, line, effort, err, c.line, c.effort, c.err)
		}
	}
}
