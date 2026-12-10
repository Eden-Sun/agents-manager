package live

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

var errUnreadable = errors.New("pane read refused")

type readStep struct {
	text string
	err  bool
}

type scriptedTUI struct {
	reads map[string][]readStep
	sent  []string
}

func newScriptedTUI(pane string, steps ...readStep) *scriptedTUI {
	return &scriptedTUI{reads: map[string][]readStep{pane: steps}}
}

func (f *scriptedTUI) pop(pane string) (string, error) {
	q := f.reads[pane]
	if len(q) == 0 {
		return "", errUnreadable
	}
	st := q[0]
	if len(q) > 1 {
		f.reads[pane] = q[1:]
	}
	if st.err {
		return "", errUnreadable
	}
	return st.text, nil
}

func (f *scriptedTUI) Read(_ context.Context, pane string) (string, error) {
	return f.pop(pane)
}

func (f *scriptedTUI) ReadStyled(_ context.Context, pane string) (Snapshot, error) {
	t, err := f.pop(pane)
	return Snapshot{Text: t, Format: "ansi"}, err
}

func (f *scriptedTUI) SendText(_ context.Context, _, text string) error {
	f.sent = append(f.sent, "text "+text)
	return nil
}

func (f *scriptedTUI) SendKey(_ context.Context, _, key string) error {
	f.sent = append(f.sent, "key "+key)
	return nil
}

func (f *scriptedTUI) keys() []string {
	var out []string
	for _, s := range f.sent {
		if strings.HasPrefix(s, "key ") {
			out = append(out, s)
		}
	}
	return out
}

func (f *scriptedTUI) texts() []string {
	var out []string
	for _, s := range f.sent {
		if strings.HasPrefix(s, "text ") {
			out = append(out, s)
		}
	}
	return out
}

func fixtureText(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func testApplier(tui Screens) *Applier {
	return &Applier{
		Screens:         tui,
		MigrationPrompt: func(s string) bool { return strings.Contains(s, "Meet GPT-6 Sol") },
		HookReviewOpen:  func(string) bool { return false },
		Busy:            func(s string) bool { return strings.Contains(s, "esc to interrupt") },
	}
}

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

const ambiguousPicker = `  Select Model and Effort

  1. gpt-5.5     First duplicate
  2. gpt-5.5     Second duplicate

  Press enter to confirm or esc to go back
`

const astraHighIdle = "› Ask Codex to do anything\n\n  gpt-6-astra high · ~/project/agents-manager · Context 3% used\n  ? for shortcuts\n"

func TestClosePickerLeavesMigrationRateLimitAndUpdateChoicesForTheUser(t *testing.T) {
	for name, file := range map[string]string{
		"migration":   "codex-0.157-model-migration.txt",
		"rate-limit":  "codex-0.157-rate-limit-switch.txt",
		"update-menu": "codex-0.155-update-menu.txt",
	} {
		t.Run(name, func(t *testing.T) {
			screen := fixtureText(t, file)
			tui := newScriptedTUI("p", readStep{text: screen})
			a := testApplier(tui)
			if a.ClosePicker(context.Background(), "p") {
				t.Fatalf("%s requires the user's choice", name)
			}
			if len(tui.keys()) != 0 {
				t.Fatalf("Escape must not dismiss %s: %v", name, tui.keys())
			}
		})
	}
}

func TestAnUnreadablePreflightDoesNotTouchAUserChoiceScreen(t *testing.T) {
	for _, file := range []string{"codex-0.157-model-migration.txt", "codex-0.157-rate-limit-switch.txt"} {
		tui := newScriptedTUI("p", readStep{err: true})
		a := testApplier(tui)
		if _, err := a.Apply(context.Background(), "p", Settings{Model: "gpt-6-astra", Effort: "high"}, boolPtr(false), []string{"model"}, "", ""); err == nil {
			t.Fatalf("%s: an unreadable preflight must fail", file)
		}
		if len(tui.sent) != 0 {
			t.Fatalf("%s: an unreadable preflight cannot authorize input: %v", file, tui.sent)
		}
	}
}

func TestAnUnreadableOrdinaryModelPickerDoesNotChooseASetting(t *testing.T) {
	emptyBox := fixtureText(t, "codex-0.155-idle.ansi")
	tui := newScriptedTUI("p",
		readStep{text: emptyBox},
		readStep{text: emptyBox},
		readStep{text: emptyBox},
		readStep{err: true},
	)
	a := testApplier(tui)
	_, err := a.Apply(context.Background(), "p", Settings{Model: "gpt-6-astra", Effort: "high"}, boolPtr(false), []string{"model"}, "", "")
	if err != ReasonPaneReadFailed {
		t.Fatalf("err = %v, want pane_read_failed", err)
	}
	if got, want := tui.texts(), []string{"text /model"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("texts = %v, want %v", got, want)
	}
	if got, want := tui.keys(), []string{"key Enter"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
}

func TestAnUnreadableFinalPickerCheckIsNotTreatedAsClosed(t *testing.T) {
	steps := []readStep{{text: modelMenu}, {text: modelMenu}, {text: modelMenu}, {text: modelMenu}, {err: true}}
	tui := &scriptedTUI{reads: map[string][]readStep{"p": steps}}
	a := testApplier(tui)
	if _, err := a.closePickerChecked(context.Background(), "p"); err == nil {
		t.Fatal("a failed final read is not proof the picker closed")
	}
	if got := len(tui.keys()); got != pickerEscapes {
		t.Fatalf("escape count = %d, want %d", got, pickerEscapes)
	}
}

func TestMissingOrAmbiguousPickerRowsDoNotAuthorizeNumberEntry(t *testing.T) {
	for _, needle := range []string{"gpt-5.5", "gpt-6-astra"} {
		steps := []readStep{{text: ambiguousPicker}}
		tui := &scriptedTUI{reads: map[string][]readStep{"p": steps}}
		a := testApplier(tui)
		pressed, err := a.pressNumber(context.Background(), "p", 1, needle)
		if err != nil || pressed {
			t.Fatalf("%s: pressed=%v err=%v", needle, pressed, err)
		}
		if len(tui.texts()) != 0 {
			t.Fatalf("%s: an ambiguous row must not receive a numeric choice: %v", needle, tui.texts())
		}
		for _, k := range tui.keys() {
			if k != "key Escape" {
				t.Fatalf("%s: picker may only be escaped, got %s", needle, k)
			}
		}
	}
}

func TestASupportedReadableEmptyComposerAllowsAVerifiedModelAndEffortApply(t *testing.T) {
	emptyBox := fixtureText(t, "codex-0.155-idle.ansi")
	tui := &scriptedTUI{reads: map[string][]readStep{"p": {
		{text: emptyBox},
		{text: emptyBox},
		{text: emptyBox},
		{text: modelMenu},
		{text: modelMenu},
		{text: effortMenu},
		{text: effortMenu},
		{text: astraHighIdle},
		{text: astraHighIdle},
	}}}
	a := testApplier(tui)
	bot := Settings{Model: "gpt-6-astra", Effort: "high"}
	seen, err := a.Apply(context.Background(), "p", bot, boolPtr(false), []string{"model", "effort"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if seen != (CodexRuntime{Model: "gpt-6-astra", Effort: "high", Fast: false}) {
		t.Fatalf("seen = %+v", seen)
	}
	if got, want := tui.sent, []string{"text /model", "key Enter", "text 1", "text 3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sent = %v, want %v", got, want)
	}
}

func boolPtr(b bool) *bool {
	return &b
}

func TestTheFallbackNeverTypesIntoAComposerThatIsNotEmpty(t *testing.T) {
	idle := fixtureText(t, "codex-0.155-idle.ansi")
	residue := strings.Replace(idle, "\x1b[2mAsk Codex to do anything", "\x1b[0m/model", 1)
	if residue == idle {
		t.Fatal("fixture has no placeholder to turn into a residue line")
	}
	tui := &scriptedTUI{reads: map[string][]readStep{"p": {
		{text: idle}, {text: idle}, {text: idle}, {text: idle}, {text: idle},
		{text: residue},
	}}}
	a := testApplier(tui)
	bot := Settings{Model: "gpt-6-astra", Effort: "high"}
	_, err := a.Apply(context.Background(), "p", bot, boolPtr(false), []string{"model", "effort"}, "0.164.0", "")
	if err != ReasonOneshotResidue {
		t.Fatalf("err = %v, want %v", err, ReasonOneshotResidue)
	}
	if got := tui.texts(); len(got) != 1 {
		t.Fatalf("typed %v: only the one-line command may be typed, no menu `/model`", got)
	}
	if got, want := tui.keys(), []string{"key Enter"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
}
