package composer

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func museFx(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/muse-1.4.28-" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMuseBusyScreensStillBusy(t *testing.T) {
	for _, fx := range []string{"thinking.txt", "thinking.ansi", "double-checking.txt", "tool-running.txt", "compacting.txt", "question.txt", "question-review.txt", "approval.txt", "queued.txt"} {
		if !MuseStillBusy(museFx(t, fx)) {
			t.Fatalf("%s must read as busy", fx)
		}
	}
	for _, fx := range []string{"idle-start.ansi", "idle-placeholder.ansi", "idle-placeholder.txt", "compacted.txt", "worked.txt", "interrupted.txt", "draft.ansi", "model-menu.txt", "trust.txt"} {
		if MuseStillBusy(museFx(t, fx)) {
			t.Fatalf("%s must not read as busy", fx)
		}
	}
}

func TestMuseUsageWarningRowDoesNotHideTheWorkingRow(t *testing.T) {
	frame := "\n────────\n❯\n────────\n  muse-ember-1.1 · low\n"
	warning := "⚠ Usage running low · week: 25% left · resets Dec 14 at 12:00 AM · /usage\n"
	short := "◆ Thinking (25m 29s · esc to interrupt)\n" +
		"  ✓ Read issue\n" +
		"  ◆ Web: QuotaStrip age text\n" +
		"  ◇ Checks, push branch, report\n" + warning + frame
	if !MuseStillBusy(short) {
		t.Fatal("warning row over a short task list must read as busy")
	}
	var long strings.Builder
	long.WriteString("◆ Thinking (25m 29s · esc to interrupt)\n")
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&long, "  ✓ Task %d\n", i)
	}
	long.WriteString(warning)
	long.WriteString(frame)
	if !MuseStillBusy(long.String()) {
		t.Fatal("warning row over a long task list must read as busy")
	}
	finished := "◆ Done.\n\n◆ Worked for 1m 01s · 4:14 PM · 11/Dec\n" + warning + frame
	if MuseStillBusy(finished) {
		t.Fatal("finished screen with a warning row must read as idle")
	}
	quoted := "◆ It printed:\n  ◆ Thinking (5s · esc to interrupt)\n\n◆ Done.\n" + frame
	if MuseStillBusy(quoted) {
		t.Fatal("an old working row quoted inside a reply must read as idle")
	}
	question := "◆ Pick one:\n  1. Red\n  2. Blue\n  Enter to select · ↑/↓ to move · Esc to interrupt\n" + warning + frame
	if got := MuseBlocked(question); got != MuseQuestion {
		t.Fatalf("question over a warning row blocked=%v want question", got)
	}
}

func TestMuseBlockedScreens(t *testing.T) {
	want := map[string]MuseBlock{
		"trust.txt":           MuseTrust,
		"login.txt":           MuseLogin,
		"question.txt":        MuseQuestion,
		"question-review.txt": MuseQuestion,
		"approval.txt":        MuseApproval,
		"model-menu.txt":      MuseMenu,
		"effort-menu.txt":     MuseMenu,
		"hud-menu.txt":        MuseMenu,
	}
	for fx, w := range want {
		if got := MuseBlocked(museFx(t, fx)); got != w {
			t.Fatalf("%s blocked=%v want %v", fx, got, w)
		}
	}
	for _, fx := range []string{"idle-start.ansi", "idle-placeholder.ansi", "thinking.txt", "tool-running.txt", "queued.txt", "slash-menu.ansi", "worked.txt"} {
		if got := MuseBlocked(museFx(t, fx)); got != MuseNotBlocked {
			t.Fatalf("%s blocked=%v want none", fx, got)
		}
	}
}

func TestMuseQuotedPromptsInAReplyAreNotBlocking(t *testing.T) {
	frame := "\n────────\n❯\n────────\n  muse-ember-1.1 · low\n"
	screens := []string{
		"◆ It printed:\n  Do you trust this workspace?\n  Use Up/Down or 1/2, then Enter. Esc quits.\n" + frame,
		"◆ It printed:\n  Log in with browser · Enter to choose\n  ↓↑ to select · Esc to quit\n" + frame,
	}
	for _, s := range screens {
		if got := MuseBlocked(s); got != MuseNotBlocked {
			t.Fatalf("quoted prompt must not block: %v", got)
		}
		if got := MuseBoxState(s); got != BoxEmpty {
			t.Fatalf("box state %v want empty", got)
		}
		if !MuseAwaitsInput(s) {
			t.Fatal("quoted prompt screen awaits input")
		}
	}
	if got := MuseBlocked("Do you trust this workspace?\n⟩ 1  Trust and continue\n  2  Quit\n"); got != MuseNotBlocked {
		t.Fatalf("missing the key legend row must not block: %v", got)
	}
	if got := MuseBlocked("  Log in with browser · Enter to choose\n  Set an API key\n"); got != MuseNotBlocked {
		t.Fatalf("login line without the select legend must not block: %v", got)
	}
	footer := "◆ The panel says:\n  Enter to select · ↑/↓ to move · Esc to interrupt\n\n◆ Done.\n\n────────\n❯\n────────\n  muse-ember-1.1 · low\n"
	if got := MuseBlocked(footer); got != MuseNotBlocked {
		t.Fatalf("quoted panel footer must not block: %v", got)
	}
	if !MuseAwaitsInput(footer) {
		t.Fatal("quoted panel footer screen awaits input")
	}
}

func TestMusePlaceholderComposerAwaitsInputInBothReadings(t *testing.T) {
	for _, fx := range []string{"idle-placeholder.ansi", "idle-placeholder.txt"} {
		s := museFx(t, fx)
		if !MuseAwaitsInput(s) || !PaneAwaitsInput("muse", s) {
			t.Fatalf("%s must await input", fx)
		}
		if got := MuseBoxState(s); got != BoxEmpty {
			t.Fatalf("%s box=%v want empty", fx, got)
		}
		if text, ok := ComposerText("muse", s); ok || text != "" {
			t.Fatalf("%s composer text must be none, got %q ok=%v", fx, text, ok)
		}
	}
	frame := func(row string) string {
		return "◆ Hi.\n\n────────\n" + row + "\n────────\n  muse-ember-1.1 · low\n"
	}
	if !MuseAwaitsInput(frame("❯ Start a message with ! to run a shell command yourself")) {
		t.Fatal("shell hint placeholder awaits input")
	}
	if !MuseAwaitsInput(frame("❯ Paste an image with Ctrl+V")) {
		t.Fatal("paste hint placeholder awaits input")
	}
	if MuseAwaitsInput(frame("❯ Type something else")) {
		t.Fatal("real typed text does not await input")
	}
	if got := MuseBoxState(frame("❯ Type something else")); got != BoxNonEmpty {
		t.Fatalf("typed text box=%v want non-empty", got)
	}
	for _, fx := range []string{"draft.ansi", "draft-multiline.ansi", "slash-menu.ansi"} {
		if MuseAwaitsInput(museFx(t, fx)) {
			t.Fatalf("%s must not await input", fx)
		}
	}
}

func TestMuseComposerStatesFromFixtures(t *testing.T) {
	cases := map[string]BoxState{
		"idle-start.ansi":       BoxEmpty,
		"idle-placeholder.ansi": BoxEmpty,
		"thinking.ansi":         BoxEmpty,
		"draft.ansi":            BoxNonEmpty,
		"draft-multiline.ansi":  BoxNonEmpty,
		"slash-menu.ansi":       BoxNonEmpty,
		"trust.txt":             BoxUnready,
		"login.txt":             BoxUnready,
		"question.txt":          BoxUnready,
		"approval.txt":          BoxUnready,
		"model-menu.txt":        BoxUnready,
	}
	for fx, w := range cases {
		if got := MuseBoxState(museFx(t, fx)); got != w {
			t.Fatalf("%s box=%v want %v", fx, got, w)
		}
	}
	if got := BoxStateFor("muse", museFx(t, "idle-placeholder.ansi")); got != BoxEmpty {
		t.Fatalf("shared box_state idle-placeholder=%v", got)
	}
	if got := BoxStateFor("muse", museFx(t, "draft.ansi")); got != BoxNonEmpty {
		t.Fatalf("shared box_state draft=%v", got)
	}
	if got := BoxStateFor("muse", museFx(t, "approval.txt")); got != BoxUnready {
		t.Fatalf("shared box_state approval=%v", got)
	}
	if !PaneAwaitsInput("muse", museFx(t, "idle-start.ansi")) || !PaneAwaitsInput("muse", museFx(t, "thinking.txt")) {
		t.Fatal("idle-start and thinking pane_ahead awaits input")
	}
	if PaneAwaitsInput("muse", museFx(t, "draft.ansi")) {
		t.Fatal("draft must not await input")
	}
	for _, fx := range []string{"question.txt", "model-menu.txt", "approval.txt", "trust.txt"} {
		if PaneAwaitsInput("muse", museFx(t, fx)) {
			t.Fatalf("%s must not await input", fx)
		}
	}
}

var museTipRowsForTest = []string{
	"Type @ to search and insert workspace file paths",
	"Start a message with ! to run a shell command yourself",
	"Paste an image with Ctrl+V",
	"Press Alt+V to dictate instead of typing",
	"Tab queues or steers while a run is active",
	"Press ? on an empty composer to see keyboard shortcuts",
	"Press Ctrl+O to expand collapsed tool output",
	"/side asks a quick question without touching this thread",
	"/fork branches the conversation from the latest point",
	"/goal pins a session objective with a progress bar",
	"/resume reopens a past session (--last for the latest)",
	"Ask to 'use a workflow' to fan out parallel agents on big tasks",
	"Say 'use a workflow' to fan out agents on big tasks",
	"Ask to monitor a running build or log and get pinged on changes",
	"/agent opens the subagent command center",
	"/tasks shows workflows, subagents and terminals in one place",
	"/loop 10m <prompt> schedules a recurring prompt",
	"Ctrl+B sends the selected task to the background queue",
	"/skills browses ready-made skills for repeatable procedures",
	"/plugins marketplace installs new commands and skills",
	"/effort adjusts reasoning depth vs speed",
	"/usage shows this session's token usage",
	"/export saves the conversation to a text file",
}

func TestMuseEveryRotatingTipReadsAsEmptyComposer(t *testing.T) {
	frame := func(row string) string {
		return "◆ Hi.\n\n────────\n" + row + "\n────────\n  muse-ember-1.1 · low\n"
	}
	for _, tip := range museTipRowsForTest {
		if !MuseAwaitsInput(frame("❯ " + tip)) {
			t.Fatalf("tip must read as empty composer: %s", tip)
		}
	}
	if !MuseAwaitsInput(frame("❯ Paste an image with Ctrl+V — file paths and URLs work too")) {
		t.Fatal("paste tip variant awaits input")
	}
	if !MuseAwaitsInput(frame("❯ Ask to monitor a running build or log and get pinged on changes")) {
		t.Fatal("monitor tip awaits input")
	}
	if !MuseAwaitsInput(museFx(t, "idle-monitor-tip.txt")) {
		t.Fatal("idle-monitor-tip fixture awaits input")
	}
	if got := MuseBoxState(museFx(t, "idle-monitor-tip.txt")); got != BoxEmpty {
		t.Fatalf("idle-monitor-tip box=%v want empty", got)
	}
}

func TestMuseUnknownTipIsEmptyInTheStyledReadingOnly(t *testing.T) {
	row := "\u001b[0m\u001b[38;2;90;160;255m❯ \u001b[0m\u001b[38;2;103;108;116mA tip a later version adds\u001b[0m"
	styled := "◆ Hi.\n\n────────\n" + row + "\n────────\n  muse-ember-1.1 · low\n"
	if !MuseAwaitsInput(styled) {
		t.Fatal("unknown styled tip reads as empty composer")
	}
	if MuseAwaitsInput(StripANSI(styled)) {
		t.Fatal("plain reading cannot see the grey tip and must not claim empty")
	}
}

func TestMuseComposerRowIsNeverThePromptEcho(t *testing.T) {
	screen := "❯ do the thing\n\n◆ Done it.\n  Second line.\n\n◆ Worked for 15m 49s · 10:39 PM · 11/Dec\n\n────────\n❯ Ask to monitor a running build or log and get pinged on changes\n────────\n  muse-ember-1.1 · high\n"
	row, ok := MusePromptEchoRow(Lines(screen))
	if !ok || row != 0 {
		t.Fatalf("prompt echo row=%d ok=%v want 0", row, ok)
	}
	reply, ok := MuseExtractReply(screen)
	if !ok || reply != "Done it.\nSecond line." {
		t.Fatalf("reply=%q ok=%v", reply, ok)
	}
	if _, ok := MusePromptEchoRow([]string{"────────", "❯ Paste an image with Ctrl+V", "────────", "  muse-ember-1.1"}); ok {
		t.Fatal("the composer row itself is never the echo")
	}
}

func TestMuseReplyIsTheLastTextBlock(t *testing.T) {
	cases := []struct {
		screen string
		want   string
		ok     bool
	}{
		{museFx(t, "worked.txt"), "Green and apple.", true},
		{museFx(t, "tool-running.txt"), "", false},
		{"❯ go\n\n◆ Starting.\n\n◆ Ran (x) & echo y — failed\n  └ unmanaged shell backgrounding is not allowed\n\n◆ Ran 2 commands · a · b ✗ · 3.1s · ctrl+o\n\n◆ Edited a.rs (+1 −1) · ctrl+o\n\n◆ Thinking (5s · esc to interrupt)\n\n────────\n❯\n────────\n  muse-ember-1.1\n", "Starting.", true},
		{"❯ go\n\n◆ First.\n\n  Second paragraph.\n\n◆ Worked for 2s · 1:00 PM · 11/Dec\n\n────────\n❯\n────────\n  muse-ember-1.1\n", "First.\n\nSecond paragraph.", true},
		{"❯ go\n\n◆ Reading a.txt now.\n\n  Read a.txt\n\n◇ Thinking (2s · esc to interrupt)\n\n────────\n❯\n────────\n  muse-ember-1.1\n", "Reading a.txt now.", true},
		{"❯ go\n\n◆ Interrupted · Report issues with /feedback\n\n────────\n❯\n────────\n  m\n", "", false},
	}
	for i, c := range cases {
		got, ok := MuseExtractReply(c.screen)
		if ok != c.ok || got != c.want {
			t.Fatalf("case %d reply=%q ok=%v want %q ok=%v", i, got, ok, c.want, c.ok)
		}
	}
}

func TestMuseWorkingLinesAreToldFromFinishedRows(t *testing.T) {
	for _, line := range []string{
		"◇ Thinking (1s · esc to interrupt)",
		"◈ Calling tools (14s · esc to interrupt)",
		"◆ Double checking (1m 03s · esc to interrupt)",
		"◈ Running command · Run sleep command — running (8s · esc to interrupt)",
		"◇ Request user input Color, Fruit — running (10s)",
		"◆ Compacting context (4s)",
		"◇ Compacting context (1m 5s)",
		"◇ Thinking (1h 2m 3s · esc to interrupt)",
		"◈ Thinking (5s · ctrl+c to interrupt)",
		"◇ Thinking (5s · esc to interrupt)   ",
		"◇ X — running (2m 10s)",
	} {
		if !MuseIsWorkingLine(line) {
			t.Fatalf("working line not recognized: %q", line)
		}
	}
	for _, line := range []string{
		"◆ It says hello.",
		"◆ Worked for 1m 01s · 4:14 PM · 11/Dec",
		"◆ Ran command · Run echo probe command · ✓ · 16s · ctrl+o",
		"◆ Ran command · Run sleep command · ⊘ · cancelled · 11s · ctrl+o",
		"◆ Context compacted",
		"◆ Wrote c.txt (+1) · ctrl+o",
		"◆ Queued input · ↑ to edit · esc to send now",
		"◆ Interrupted · Report issues with /feedback",
		"◆ I waited (about 5s) for it",
		"• Working (4s • esc to interrupt)",
		"  ◇ Thinking (1s · esc to interrupt)",
		"● Thinking (5s · esc to interrupt)",
		"Thinking (5s · esc to interrupt)",
		"◇ Thinking (5s · esc to interrupt",
		"◇ Thinking (5s · esc to cancel)",
		"◇ Thinking (5s · esc to interrupt it)",
		"◇ Thinking (5s · esc to interrupt · more)",
		"◇ Thinking (soon · esc to interrupt)",
		"◇ Thinking ( · esc to interrupt)",
		"◇ Thinking (5 · esc to interrupt)",
		"◇ Thinking (5s later · esc to interrupt)",
		"◇ Thinking (esc to interrupt)",
		"◇ Thinking (5s)",
		"◇ Read the file (5s)",
		"◇ Compacting context later (5s)",
		"◇ Not Compacting context (5s)",
		"◇ Request user input Color — running soon (5s)",
		"◇ Compacting context (soon)",
	} {
		if MuseIsWorkingLine(line) {
			t.Fatalf("finished row misread as working: %q", line)
		}
	}
}

func TestMuseQuotaFastNoticeReadsAsMenu(t *testing.T) {
	screen := "── Voice input (⌥ + v to start) ────────────────────────\n" +
		"You're using your quota fast\n" +
		"At this pace your 5-hour quota runs out in about 5 minutes (resets at 5:30 PM).\n" +
		"▸ Switch to Spark — about 5× more turns\n" +
		"  Spark becomes your default model. Switch back anytime with /model.\n" +
		"  Keep going\n" +
		"────────────────────────────────────────────────────────\n" +
		"  muse-wonder-1.0 · high · ~/project/wt · Launch overrides\n"
	if got := MuseBlocked(screen); got != MuseMenu {
		t.Fatalf("quota fast notice: got %v, want MuseMenu", got)
	}
	if got := MuseBoxState(screen); got != BoxUnready {
		t.Fatalf("quota fast notice box: got %v, want BoxUnready", got)
	}
	if MuseAwaitsInput(screen) {
		t.Fatal("quota fast menu must not read as awaiting typed input")
	}
}

func TestMuseLabeledTopRuleReadsAsEmptyOrDraftComposer(t *testing.T) {
	idle := "  Muse Code 1.4.28\n\n" +
		"── Voice input (⌥ + v to start) ────────────────────────\n" +
		"❯\n" +
		"────────────────────────────────────────────────────────\n" +
		"  muse-ember-1.1 · high · ~/project/wt · ctx — · session 01a277c7\n"
	if got := MuseBoxState(idle); got != BoxEmpty {
		t.Fatalf("labeled top rule idle: got %v, want BoxEmpty", got)
	}
	if !MuseAwaitsInput(idle) || !PaneAwaitsInput("muse", idle) {
		t.Fatal("labeled top rule idle must await input")
	}

	draft := "── Voice input (⌥ + v to start) ────────────────────────\n" +
		"❯ hello world\n" +
		"────────────────────────────────────────────────────────\n" +
		"  muse-ember-1.1 · high\n"
	if got := MuseBoxState(draft); got != BoxNonEmpty {
		t.Fatalf("labeled top rule draft: got %v, want BoxNonEmpty", got)
	}
	if got, ok := ComposerText("muse", draft); !ok || got != "hello world" {
		t.Fatalf("labeled top rule draft text: got (%q, %v)", got, ok)
	}
}
