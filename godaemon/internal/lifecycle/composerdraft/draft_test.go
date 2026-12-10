package composerdraft

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	oneLine    = "fixture draft alpha beta gamma"
	threeLines = "fixture line one\nfixture line two\nfixture line three"
)

func TestEveryKindReadsItsRealDraftAndItsRealClearedBox(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ kind, draft, cleared, text string }{
		{"claude", "claude-2.1.281-draft.ansi", "claude-2.1.281-draft-cleared.ansi", oneLine},
		{"claude", "claude-2.1.281-multiline-draft.ansi", "claude-2.1.281-multiline-cleared.ansi", threeLines},
		{"codex", "codex-0.155-draft.ansi", "codex-0.155-draft-cleared.ansi", oneLine},
		{"codex", "codex-0.155-multiline-draft.ansi", "codex-0.155-multiline-cleared.ansi", threeLines},
		{"grok", "grok-1.0.41-draft.ansi", "grok-1.0.41-draft-cleared.ansi", oneLine},
		{"grok", "grok-1.0.41-multiline-draft.ansi", "grok-1.0.41-multiline-cleared.ansi", threeLines},
	} {
		draft, cleared := fixture(t, c.draft), fixture(t, c.cleared)
		eq(t, delivery.Recognizers{}.BoxState(c.kind, draft), composer.BoxNonEmpty, c.kind+" draft")
		got, ok := composer.ComposerText(c.kind, draft)
		eq(t, ok && got == c.text, true, c.kind+" text "+got)
		eq(t, delivery.Recognizers{}.BoxState(c.kind, cleared), composer.BoxEmpty, c.kind+" cleared")
		_, ok = composer.ComposerText(c.kind, cleared)
		eq(t, ok, false, c.kind+" cleared text")
	}
}

func TestALongClaudeDraftReadsWhole(t *testing.T) {
	t.Parallel()
	long := fixture(t, "claude-2.1.281-folded-draft.ansi")
	eq(t, delivery.Recognizers{}.BoxState("claude", long), composer.BoxNonEmpty, "state")
	text, _ := composer.ComposerText("claude", long)
	eq(t, strings.HasPrefix(text, "fixture folded row 1\n") && strings.HasSuffix(text, "fixture folded row 14"), true, text)
}

func TestAClaudeDraftWithABlankRowReadsWhole(t *testing.T) {
	t.Parallel()
	multi := fixture(t, "claude-2.1.281-multiline-draft.ansi")
	screen := strings.Replace(multi, "fixture line one\r\n", "fixture line one\r\n\r\n", 1)
	if screen == multi {
		t.Fatal("fixture 換行的寫法變了")
	}
	head, _ := composer.ComposerText("claude", screen)
	eq(t, head, "fixture line one", "old reading stops at the blank row")
	whole, _ := composer.ComposerTextWhole("claude", screen)
	eq(t, whole, "fixture line one\n\nfixture line two\nfixture line three", "whole")
	whole, _ = composer.ComposerTextWhole("claude", multi)
	eq(t, whole, threeLines, "whole multi")
	for kind, name := range map[string]string{"codex": "codex-0.155-multiline-draft.ansi", "grok": "grok-1.0.41-multiline-draft.ansi"} {
		d := fixture(t, name)
		a, _ := composer.ComposerTextWhole(kind, d)
		b, _ := composer.ComposerText(kind, d)
		eq(t, a, b, kind)
	}
}

func TestOnlyVerifiedKindsGetTheActions(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"claude", "codex", "grok"} {
		eq(t, slices.Equal(Actions(kind), []string{"submit", "clear"}), true, kind)
	}
	eq(t, len(Actions("shell")), 0, "shell")
}

func TestALongDraftIsCutForDisplayButIdentifiedByFullTextAndRunPane(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("字", DraftShownChars+20)
	text, cut := Shown(long)
	eq(t, len([]rune(text)), DraftShownChars, "shown")
	eq(t, cut, true, "cut")
	token := DraftToken("run-1", "pane-1", long)
	eq(t, len(token), 64, "token")
	eq(t, sameDraft(token, "run-1", "pane-1", long), true, "same")
	eq(t, sameDraft(token, "run-1", "pane-1", long+"changed suffix"), false, "suffix")
	eq(t, sameDraft(token, "run-2", "pane-1", long), false, "run")
	eq(t, sameDraft(token, "run-1", "pane-2", long), false, "pane")
	s, c := Shown("短短一句")
	eq(t, s == "短短一句" && !c, true, "short")
}

func TestAFullDraftTokenChangesWhenOnlyTheUnshownSuffixChanges(t *testing.T) {
	t.Parallel()
	prefix := strings.Repeat("a", DraftShownChars)
	if DraftToken("run-1", "pane-1", prefix+"suffix one") == DraftToken("run-1", "pane-1", prefix+"suffix two") {
		t.Fatal("suffix change must change the token")
	}
}

func TestNr1913SnapshotChecksContentAndMetadataEvenWithZeroRevision(t *testing.T) {
	t.Parallel()
	before := Read{PaneID: "pane-a", Source: "visible", Format: "ansi", Text: "────\n❯ draft\n────"}
	eq(t, SameSnapshot("claude", before, before), true, "same")
	for _, field := range []string{"pane", "source", "format", "text"} {
		after := before
		switch field {
		case "pane":
			after.PaneID = "other"
		case "source":
			after.Source = "recent"
		case "format":
			after.Format = "text"
		default:
			after.Text = "changed"
		}
		eq(t, SameSnapshot("claude", before, after), false, field)
	}
	long := before
	long.Truncated = true
	eq(t, SameSnapshot("claude", long, long), true, "truncated")
	eq(t, SameSnapshot("claude", before, long), true, "truncated vs not")
}

func TestNr1936ComposerFrameIgnoresBackgroundButRejectsDraftGeometryAndMetadataChanges(t *testing.T) {
	t.Parallel()
	for kind, text := range map[string]string{
		"claude": fixture(t, "claude-2.1.281-multiline-draft.ansi"),
		"codex":  fixture(t, "codex-0.155-multiline-draft.ansi"),
		"grok":   fixture(t, "grok-1.0.41-multiline-draft.ansi"),
		"agy":    "────\n> draft\n────",
	} {
		real := Read{PaneID: "pane", Source: "visible", Format: "ansi", Text: text}
		eq(t, SameSnapshot(kind, real, real), true, kind)
	}
	before := Read{PaneID: "pane", Source: "visible", Format: "ansi",
		Text: "✻ Crunching… (1s · esc to interrupt)\n────\n❯ draft\n────\n u | proj | model | 5h:90%(rst 2h 3m) | 7d:90%"}
	after := before
	after.Text = strings.NewReplacer("✻", "✽", "(1s ·", "(2s ·", "2h 3m", "2h 2m").Replace(after.Text)
	after.Revision = 99
	eq(t, SameSnapshot("claude", before, after), true, "background redraw")
	for _, text := range []string{
		strings.ReplaceAll(after.Text, "draft", "other draft"),
		strings.ReplaceAll(after.Text, "────", "─────"),
		"new row\n" + after.Text,
	} {
		changed := after
		changed.Text = text
		eq(t, SameSnapshot("claude", before, changed), false, text)
	}
	clipped := after
	clipped.Text = "❯ draft"
	eq(t, SameSnapshot("claude", before, clipped), false, "clipped")
}

func TestComposerSubmitDoesNotUseAnOutOfRootTranscriptAsProof(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "draft")
	outside := t.TempDir() + "/foreign.jsonl"
	if err := writeFile(outside, "{}\n"); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE runs SET native_session_id='session-guard', transcript_path=? WHERE id='r'", outside)
	f.reload()
	f.svc.Host = fakeHost{local: true, allowed: false}
	f.pane.noSize = true
	if _, err := f.svc.DraftProof(context.Background(), f.pane, f.run, f.bot, "pane-d", "draft"); err == nil {
		t.Fatal("out-of-root file cannot become composer submission proof")
	}
	f.svc.Host = fakeHost{local: true, allowed: true}
	p, err := f.svc.DraftProof(context.Background(), f.pane, f.run, f.bot, "pane-d", "draft")
	eq(t, err == nil && p.Kind == delivery.ProofTranscript, true, "an allowed transcript is the proof")
	f.svc.Host = fakeHost{hostErr: errors.New("db down")}
	_, err = f.svc.DraftProof(context.Background(), f.pane, f.run, f.bot, "pane-d", "draft")
	eq(t, conflictBody(t, err)["reason"], any("host_unreadable"), "host unreadable")
}

func TestABusyBoxSaysWhatIsInItAndWhatCanBeDone(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "一段留在框裡的假草稿")
	busy := notAttempted("r", "composer_busy", true)
	body := conflictBody(t, f.svc.WithDraft(context.Background(), f.pane, f.run, f.bot, busy))
	eq(t, body["reason"], any("composer_busy"), "reason")
	eq(t, body["draft"], any("一段留在框裡的假草稿"), "draft")
	eq(t, body["draft_truncated"], any(false), "truncated")
	eq(t, len(body["draft_token"].(string)), 64, "token")
	eq(t, slices.Equal(body["draft_actions"].([]string), []string{"submit", "clear"}), true, "actions")
	eq(t, len(f.pane.keys), 0, "只看、不按")
	other := ports.NewLcConflict("dialog_open", nil)
	eq(t, f.svc.WithDraft(context.Background(), f.pane, f.run, f.bot, other) == error(other), true, "other conflicts pass through")
	_, busyHadNoFields := busy.Body["draft"]
	eq(t, busyHadNoFields, false, "the original error is not mutated")
}

func TestAnUnseenLongSuffixChangeBlocksClearEvenWhenThePrefixMatches(t *testing.T) {
	t.Parallel()
	original := strings.Repeat("a", DraftShownChars) + "suffix one"
	changed := strings.Repeat("a", DraftShownChars) + "suffix two"
	f := newFx(t, "claude", original)
	busy := conflictBody(t, f.svc.WithDraft(context.Background(), f.pane, f.run, f.bot, notAttempted("r", "composer_busy", true)))
	eq(t, busy["draft"], any(strings.Repeat("a", DraftShownChars)), "shown prefix")
	old := busy["draft_token"].(string)
	f.pane.composer = []string{changed}
	body := conflictBody(t, f.clear(old, false))
	eq(t, body["reason"], any("draft_changed"), "reason")
	eq(t, body["draft_token"] != any(old), true, "new token")
	eq(t, len(f.pane.keys), 0, "no key")
	eq(t, f.pane.composer[0], changed, "kept")
}

func TestADraftThatChangedIsNeitherClearedNorTypedOver(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "別人剛打的另一段")
	body := conflictBody(t, f.clear("一段留在框裡的假草稿", false))
	eq(t, body["reason"], any("draft_changed"), "reason")
	eq(t, body["draft"], any("別人剛打的另一段"), "draft")
	eq(t, len(f.pane.keys), 0, "no key")
}

func TestClearRechecksTheComposerAfterValidationAndPreservesANewDraft(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "draft A")
	old := f.token()
	f.race("draft_before_clear_key", func() { f.pane.composer = []string{"draft B"} })
	body := conflictBody(t, f.clear(old, false))
	eq(t, body["reason"], any("draft_changed"), "reason")
	eq(t, body["draft"], any("draft B"), "draft")
	eq(t, body["draft_token"] != any(old), true, "new token")
	eq(t, len(f.pane.keys), 0, "no ctrl+c")
	eq(t, f.pane.composer[0], "draft B", "kept")
}

func TestClearRejectsAFramePositionChangeEvenWhenTheDraftTextMatches(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "draft A")
	token := f.token()
	f.race("draft_before_clear_key", func() { f.pane.transcript = append(f.pane.transcript, "composer moved one row") })
	body := conflictBody(t, f.clear(token, false))
	eq(t, body["reason"], any("draft_changed"), "reason")
	eq(t, body["draft"], any("draft A"), "draft")
	eq(t, body["draft_token"], any(token), "content identity is unchanged")
	eq(t, len(f.pane.keys), 0, "no ctrl+c")
}

func TestClearRejectsARunThatStoppedBeforeCtrlC(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "draft A")
	token := f.token()
	f.race("draft_before_clear_key", func() { f.exec("UPDATE runs SET state='stopping' WHERE id='r'") })
	body := conflictBody(t, f.clear(token, false))
	eq(t, body["reason"], any("draft_changed"), "reason")
	eq(t, body["draft"], any("draft A"), "draft")
	eq(t, len(f.pane.keys), 0, "no ctrl+c")
}

func TestADraftThatWillNotClearBlocksThePrompt(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "一段留在框裡的假草稿")
	token := f.token()
	f.race("draft_after_clear_key", func() { f.pane.composer = []string{"清不掉的殘字"} })
	body := conflictBody(t, f.clear(token, false))
	eq(t, body["reason"], any("draft_uncleared"), "reason")
	eq(t, body["sent"], any(false), "sent")
	eq(t, body["draft"], any("清不掉的殘字"), "draft")
}

func TestAnEmptyBoxRejectsTheStaleClearTokenWithoutSendingThePrompt(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "一段留在框裡的假草稿")
	token := f.token()
	f.pane.composer = nil
	body := conflictBody(t, f.clear(token, false))
	eq(t, body["reason"], any("draft_gone"), "reason")
	eq(t, body["sent"], any(false), "sent")
	eq(t, len(f.pane.keys), 0, "no key")
}

func TestAnEmptyNewRunRejectsAClearTokenFromTheReplacedRun(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "draft A")
	token := f.token()
	f.exec("UPDATE runs SET state='exited' WHERE id='r'")
	f.exec("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, herdr_session, pane_typed, started_at) VALUES ('r2','b','running','idle','ws-1','pane-e','test',1,'t2')")
	f.reload()
	f.pane = &fakePane{id: "pane-e", kind: "claude"}
	body := conflictBody(t, f.clear(token, false))
	eq(t, body["reason"], any("draft_gone"), "reason")
	eq(t, len(f.pane.keys), 0, "no key")
}

func TestARunningTurnNeverGetsTheClearKey(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "一段留在框裡的假草稿")
	body := conflictBody(t, f.clear("一段留在框裡的假草稿", true))
	eq(t, body["reason"], any("draft_clear_while_busy"), "reason")
	eq(t, len(f.pane.keys), 0, "no key")
	eq(t, f.pane.composer[0], "一段留在框裡的假草稿", "kept")
}

func TestUnverifiedKindsAndPanelessRunsAreRefusedBeforeAnyRead(t *testing.T) {
	t.Parallel()
	f := newFx(t, "agy", "draft")
	eq(t, conflictBody(t, f.clear("x", false))["reason"], any("draft_clear_unsupported"), "agy")
	f = newFx(t, "claude", "draft")
	f.run.PaneID = nil
	eq(t, conflictBody(t, f.clear("x", false))["reason"], any("draft_gone"), "no pane")
	eq(t, f.pane.reads, 0, "nothing read")
}

func TestNr1913ZeroRevisionClearRejectsChangedScreenWithSameDraft(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "draft A")
	token := f.token()
	f.race("draft_before_clear_key", func() { f.pane.transcript = append(f.pane.transcript, "new output") })
	eq(t, conflictBody(t, f.clear(token, false))["reason"], any("draft_changed"), "reason")
	eq(t, len(f.pane.keys), 0, "no key")
	eq(t, f.pane.composer[0], "draft A", "kept")
}

func TestALongHistoryPaneStillOffersAndClearsItsDraft(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "draft A")
	f.pane.truncated = true
	if err := f.clear(f.token(), false); err != nil {
		t.Fatal(err)
	}
	eq(t, len(f.pane.keys) == 1 && f.pane.keys[0][0] == "ctrl+c", true, "ctrl+c")
	eq(t, len(f.pane.composer), 0, "cleared")
}

func TestNr1913ZeroRevisionStableClearSucceeds(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "draft A")
	if err := f.clear(f.token(), false); err != nil {
		t.Fatal(err)
	}
	eq(t, len(f.pane.keys) == 1 && f.pane.keys[0][0] == "ctrl+c", true, "ctrl+c")
	eq(t, len(f.pane.composer), 0, "cleared")
}

func TestNr1936IdleAndWorkingTimersAllowStableClearButRejectDraftEdits(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"grok", "claude"} {
		for _, working := range []bool{false, true} {
			for _, changed := range []bool{false, true} {
				f := newFx(t, kind, "draft A")
				f.pane.spinner = 1
				if working {
					f.exec("UPDATE runs SET agent_status='working' WHERE id='r'")
					f.reload()
				}
				token := f.token()
				if changed {
					f.race("draft_before_clear_key", func() { f.pane.composer = []string{"draft B"} })
				}
				err := f.clear(token, false)
				if changed {
					eq(t, conflictBody(t, err)["reason"], any("draft_changed"), "changed")
					eq(t, len(f.pane.keys), 0, "no key")
					eq(t, f.pane.composer[0], "draft B", "kept")
					continue
				}
				if err != nil {
					t.Fatalf("%s working=%v: %v", kind, working, err)
				}
				eq(t, len(f.pane.keys) == 1 && f.pane.keys[0][0] == "ctrl+c", true, "ctrl+c")
				eq(t, len(f.pane.composer), 0, "cleared")
				eq(t, f.pane.reads >= 2, true, "reread")
			}
		}
	}
}

func TestAgyTrustDialogIsNotOfferedAsDraft(t *testing.T) {
	t.Parallel()
	f := newFx(t, "agy")
	f.pane.screen = "Accessing workspace:\n/home/user/project\n\n\x1b[1mDo you trust the contents of this project?\x1b[0m\n\n\x1b[36m> Yes, I trust this folder\x1b[0m\n\x1b[2m  No, exit\x1b[0m\n"
	state, draft, _, err := f.svc.ReadDraft(context.Background(), f.pane, "pane-d", "agy")
	eq(t, err == nil && state == composer.BoxUnready && draft == nil, true, "unready")
	snap, err := f.svc.Snapshot(context.Background(), f.pane, f.run, f.bot)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, snap["state"], any("dialog"), "state")
	eq(t, snap["draft"], nil, "draft")
	eq(t, len(snap["draft_actions"].([]string)), 0, "actions")
}

func TestTheCodexHookReviewBoxIsADialogNotADraftAndNoDraftActionTouchesIt(t *testing.T) {
	t.Parallel()
	review := fixture(t, "codex-0.169.1-hooks-review.txt")
	eq(t, composer.BoxStateFor("codex", review), composer.BoxNonEmpty, "前提：光看輸入框記號會把選項讀成草稿")
	f := newFx(t, "codex")
	f.pane.screen = review
	state, draft, _, err := f.svc.ReadDraft(context.Background(), f.pane, "pane-d", "codex")
	eq(t, err == nil && state == composer.BoxUnready && draft == nil, true, "unready")
	snap, err := f.svc.Snapshot(context.Background(), f.pane, f.run, f.bot)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, snap["state"], any("dialog"), "state")
	dialog := snap["dialog"].(map[string]any)
	eq(t, dialog["code"], any("codex_hook_review"), "code")
	eq(t, strings.Contains(dialog["text"].(string), "重新啟動"), true, "text")
	eq(t, snap["draft"], nil, "draft")
	eq(t, snap["draft_token"], nil, "token")
	eq(t, len(snap["draft_actions"].([]string)), 0, "actions")
	stale := DraftToken(f.run.ID, "pane-d", "1. Review hooks\n2. Trust all and continue\n3. Continue without trusting (hooks won't run)")
	body := conflictBody(t, f.clear(stale, false))
	eq(t, body["reason"], any("dialog_open"), "clear reason")
	eq(t, body["dialog"], any("codex_hook_review"), "clear dialog")
	eq(t, len(f.pane.keys), 0, "一個鍵都不按")
}

func TestACodexLongDraftWithBlankRowsIsReadBackWholeOnTheGetPath(t *testing.T) {
	t.Parallel()
	want := strings.TrimRight(fixture(t, "codex-synthetic-long-draft.expected.txt"), "\n")
	f := newFx(t, "codex")
	f.pane.screen = fixture(t, "codex-synthetic-long-draft.txt")
	state, draft, _, err := f.svc.ReadDraft(context.Background(), f.pane, "pane-d", "codex")
	eq(t, err == nil && state == composer.BoxNonEmpty && draft != nil && *draft == want, true, "whole draft")
	snap, err := f.svc.Snapshot(context.Background(), f.pane, f.run, f.bot)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, snap["draft"], any(want), "snapshot draft")
	eq(t, snap["draft_truncated"], any(false), "not truncated")
	eq(t, len(snap["draft_token"].(string)), 64, "token")
}

func TestAHistoryPromptAboveAssistantOutputIsNotADraftOnTheGetPath(t *testing.T) {
	t.Parallel()
	f := newFx(t, "codex")
	f.pane.screen = "› 舊問題\n• 舊回覆\n  續行\n"
	state, draft, _, err := f.svc.ReadDraft(context.Background(), f.pane, "pane-d", "codex")
	eq(t, err == nil && state == composer.BoxUnready && draft == nil, true, "unready")
}

func TestSnapshotReportsEmptyDraftAndBusyAndRefusesWithoutAPane(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude")
	snap, err := f.svc.Snapshot(context.Background(), f.pane, f.run, f.bot)
	eq(t, err == nil && snap["state"] == any("empty") && snap["busy"] == any(false), true, "empty")
	f.pane.composer = []string{"draft"}
	f.run.AgentStatus = "working"
	snap, _ = f.svc.Snapshot(context.Background(), f.pane, f.run, f.bot)
	eq(t, snap["state"] == any("draft") && snap["busy"] == any(true), true, "draft busy")
	eq(t, snap["draft_token"], any(DraftToken("r", "pane-d", "draft")), "token")
	f.run.PaneID = nil
	_, err = f.svc.Snapshot(context.Background(), f.pane, f.run, f.bot)
	var lc *ports.LcError
	eq(t, errors.As(err, &lc) && lc.Kind == ports.LcNotFound, true, "no pane is 404")
}

func TestAReadOfAnotherPaneIsUnreadable(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "draft")
	_, _, _, err := f.svc.ReadDraft(context.Background(), f.pane, "pane-x", "claude")
	eq(t, err == nil, true, "fake echoes the asked pane")
	other := wrongPane{f.pane}
	_, _, _, err = f.svc.ReadDraft(context.Background(), other, "pane-d", "claude")
	eq(t, err != nil, true, "another pane's read is refused")
	_, err = f.svc.Snapshot(context.Background(), other, f.run, f.bot)
	eq(t, conflictBody(t, err)["reason"], any("composer_unreadable"), "unreadable")
}

type wrongPane struct{ *fakePane }

func (w wrongPane) ReadSnapshot(ctx context.Context, _, source string, n uint32) (Read, error) {
	return w.fakePane.ReadSnapshot(ctx, "pane-other", source, n)
}

func TestPlannedAuthorityRejectsAChangedBindingOrSession(t *testing.T) {
	t.Parallel()
	f := newFx(t, "claude", "draft")
	ctx := context.Background()
	eq(t, f.svc.PlannedAuthorityMatches(ctx, f.run, nil), true, "same")
	moved := f.run
	pane := "pane-z"
	moved.PaneID = &pane
	eq(t, f.svc.PlannedAuthorityMatches(ctx, moved, nil), false, "pane")
	proof := delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogClaude, Path: "/t", SessionID: "s"}
	eq(t, f.svc.PlannedAuthorityMatches(ctx, f.run, &proof), false, "session not bound")
	eq(t, Service{}.PlannedAuthorityMatches(ctx, f.run, nil), false, "no store")
	_ = db.Run{}
}
