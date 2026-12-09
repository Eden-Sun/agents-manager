package rewind

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func drive(f *fakeTUI, target string, skip int) (Done, *Fail) {
	return (&Driver{Pane: f, Timing: fastTiming}).Drive(target, skip)
}

func driveWithIdentity(f *fakeTUI, target string, skip int, unique bool) (Done, *Fail) {
	return (&Driver{Pane: f, Timing: fastTiming}).DriveWithIdentity(target, skip, unique)
}

func plainScreen(t *testing.T, f *fakeTUI) string {
	t.Helper()
	raw, err := f.Read()
	if err != nil {
		t.Fatal(err)
	}
	return composer.PlainWithoutHints("claude", raw)
}

func kindOf(f *Fail) FailKind {
	if f == nil {
		return ""
	}
	return f.Kind
}

func expectFail(t *testing.T, fail *Fail, want FailKind) {
	t.Helper()
	if kindOf(fail) != want {
		t.Fatalf("失敗種類 = %q（%v），要 %q", kindOf(fail), fail, want)
	}
}

func hasKey(log []string, key string) bool {
	for _, k := range log {
		if k == key {
			return true
		}
	}
	return false
}

func TestTheFakeTUIRendersWhatTheRealParsersRead(t *testing.T) {
	f := newFakeTUI([]string{promptA, secondPrompt, promptC}, tuiFaults{})
	screen := plainScreen(t, f)
	if InRewindUI(screen) {
		t.Fatal("閒著的畫面不在 rewind UI")
	}
	if _, ok := composer.ComposerText("claude", screen); ok {
		t.Fatal("閒著的輸入列是空的")
	}
	if err := f.SendText("/rewind"); err != nil {
		t.Fatal(err)
	}
	if err := f.SendKeys([]string{"Enter"}); err != nil {
		t.Fatal(err)
	}
	m, ok := ParseMenu(plainScreen(t, f))
	if !ok || m.Selected != nil {
		t.Fatalf("選單一開始游標在 (current)：ok=%v", ok)
	}
	if err := f.SendKeys([]string{"Up", "Up"}); err != nil {
		t.Fatal(err)
	}
	m, ok = ParseMenu(plainScreen(t, f))
	if !ok || m.Selected == nil || !EntryMatches(*m.Selected, secondPrompt) {
		t.Fatal("往上兩格到 SECOND")
	}
	if err := f.SendKeys([]string{"Enter"}); err != nil {
		t.Fatal(err)
	}
	c, ok := ParseConfirm(plainScreen(t, f))
	if !ok || !ConfirmMatches(c.Quoted, secondPrompt) {
		t.Fatal("確認頁的字要對上 SECOND")
	}
}

func TestTheNormalPathRestoresTheRightMessageAndClearsThePane(t *testing.T) {
	f := newFakeTUI([]string{promptA, secondPrompt, promptC}, tuiFaults{})
	done, fail := drive(f, secondPrompt, 0)
	if fail != nil {
		t.Fatal(fail)
	}
	if !done.PaneCleared {
		t.Error("pane_cleared")
	}
	if f.restoredAt() != 1 {
		t.Errorf("倒回到 SECOND 之前：restored=%d", f.restoredAt())
	}
	if !reflect.DeepEqual(f.entries, []string{promptA}) {
		t.Errorf("對話剩下：%q", f.entries)
	}
	if f.uiState().kind != uiIdle {
		t.Error("回到閒著的畫面")
	}
	if f.composerText() != "" {
		t.Errorf("輸入列清空（原文交給網頁）：%q", f.composerText())
	}
	want := []string{"text:/rewind", "Enter", "Up", "Up", "Enter", "1", "ctrl+c"}
	if !reflect.DeepEqual(f.keyLog(), want) {
		t.Errorf("按鍵序列：%q", f.keyLog())
	}
}

func TestAttachmentConfirmationRestoresOnlyAfterTheFullBodyMatches(t *testing.T) {
	target := attachmentPrompt("saw this 所以這是包含 self-host的吧", "/project/a.png")
	heading := "附加圖片（請讀取這個檔案來查看）："
	for _, tc := range []struct {
		body     string
		succeeds bool
	}{
		{"saw this 所以這是包含 self-host的吧", true},
		{"saw this 所以這是包含", false},
	} {
		f := newFakeTUI([]string{promptA, target, promptC}, tuiFaults{confirmText: "[Image #1]" + tc.body + "\n\n" + heading})
		done, fail := driveWithIdentity(f, target, 0, true)
		if tc.succeeds {
			if fail != nil || !done.PaneCleared {
				t.Fatalf("完整內容要能倒回：%v", fail)
			}
			if f.restoredAt() != 1 {
				t.Errorf("restored=%d", f.restoredAt())
			}
			continue
		}
		expectFail(t, fail, TextMismatch)
		if f.restoredAt() != -1 {
			t.Error("不該倒回")
		}
		if hasKey(f.keyLog(), "1") {
			t.Error("不該按 1")
		}
	}
}

func TestHiddenAttachmentPathsRequireAUniqueCLICandidateToo(t *testing.T) {
	target := attachmentPrompt("same body", "/project/a.png")
	other := attachmentPrompt("same body", "/project/b.png")
	f := newFakeTUI([]string{other, target}, tuiFaults{confirmText: "[Image #1]same body\n\n附加圖片（請讀取這個檔案來查看）："})
	_, fail := driveWithIdentity(f, target, 0, true)
	expectFail(t, fail, TextMismatch)
	if f.restoredAt() != -1 {
		t.Error("不該倒回")
	}
	if hasKey(f.keyLog(), "1") {
		t.Error("不該按 1")
	}
}

func TestImageOnlyConfirmationWithTwoPathsCanRewind(t *testing.T) {
	target := attachmentPrompt("", "/project/a.png", "/project/b.png")
	f := newFakeTUI([]string{promptA, target, promptC}, tuiFaults{confirmText: "[Image #1][Image #2]" + target})
	done, fail := drive(f, target, 0)
	if fail != nil || !done.PaneCleared {
		t.Fatalf("兩張圖只有佔位不同也要能倒回：%v", fail)
	}
	if f.restoredAt() != 1 {
		t.Errorf("restored=%d", f.restoredAt())
	}
}

func TestALongRefillSeenOnlyByItsTailIsStillCleared(t *testing.T) {
	long := thirtyLines()
	f := newFakeTUI([]string{promptA, long, promptC}, tuiFaults{composerTail: 3})
	done, fail := drive(f, long, 0)
	if fail != nil {
		t.Fatal(fail)
	}
	if !done.PaneCleared {
		t.Error("只看得到尾巴的也要清掉")
	}
	if f.composerText() != "" {
		t.Errorf("輸入列：%q", f.composerText())
	}
}

func TestItWaitsForTheCtrlCHintToGoAwayBeforeReturning(t *testing.T) {
	f := newFakeTUI([]string{promptA, secondPrompt, promptC}, tuiFaults{ctrlCHintReads: 5})
	if _, fail := drive(f, secondPrompt, 0); fail != nil {
		t.Fatal(fail)
	}
	if f.hintLeft != 0 {
		t.Errorf("回來的時候提示已經不在了：hint_left=%d", f.hintLeft)
	}
	raw, _ := f.Read()
	if strings.Contains(raw, "Press Ctrl-C again") {
		t.Error("提示不該還在畫面上")
	}
}

func TestAStyledScreenWithADimSuggestionCanStillRewind(t *testing.T) {
	f := newFakeTUI([]string{promptA, secondPrompt, promptC}, tuiFaults{styledHint: "重建 release 並重啟 daemon"})
	done, fail := drive(f, secondPrompt, 0)
	if fail != nil || !done.PaneCleared {
		t.Fatalf("dim 建議句不擋倒回：%v", fail)
	}
	if f.restoredAt() != 1 {
		t.Errorf("restored=%d", f.restoredAt())
	}
}

func TestAStyledScreenWithTypedTextIsStillBusy(t *testing.T) {
	f := newFakeTUI([]string{promptA, secondPrompt}, tuiFaults{styledHint: "unused", composer: "half typed"})
	_, fail := drive(f, secondPrompt, 0)
	expectFail(t, fail, ComposerBusy)
	if len(f.keyLog()) != 0 {
		t.Errorf("一個字都不打：%q", f.keyLog())
	}
}

func fakeHerdrPaneRead(t *testing.T, text string) (string, func() map[string]any) {
	t.Helper()
	dir, err := os.MkdirTemp("", "rewind-herdr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	seen := make(chan map[string]any, 1)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadString('\n')
				if err != nil {
					return
				}
				var req struct {
					ID     string         `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if json.Unmarshal([]byte(line), &req) != nil {
					return
				}
				if req.Method == "pane.read" {
					select {
					case seen <- req.Params:
					default:
					}
				}
				body, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"read": map[string]any{
					"pane_id": "w1:p1", "source": "visible", "format": "ansi", "text": text, "revision": 1, "truncated": false,
				}}})
				conn.Write(append(body, '\n'))
			}()
		}
	}()
	return socket, func() map[string]any {
		select {
		case p := <-seen:
			return p
		default:
			return nil
		}
	}
}

func TestTheRealPaneIsReadWithStyles(t *testing.T) {
	suggestion := fx(t, "claude-2.1.280-prompt-suggestion.ansi")
	socket, params := fakeHerdrPaneRead(t, suggestion)
	pane := HerdrPane{Client: herdr.NewClient(socket), PaneID: "w1:p1"}
	raw, err := pane.Read()
	if err != nil {
		t.Fatal(err)
	}
	read := params()
	if read == nil {
		t.Fatal("pane.read 沒有被呼叫")
	}
	if read["format"] != "ansi" {
		t.Errorf("要帶樣式讀：%v", read)
	}
	if _, ok := composer.ComposerText("claude", composer.PlainWithoutHints("claude", raw)); ok {
		t.Error("讀回來的建議句判成空的輸入列")
	}
}

func TestAConfirmPageWithOtherTextBacksOutWithoutRestoring(t *testing.T) {
	f := newFakeTUI([]string{promptA, secondPrompt, promptC}, tuiFaults{confirmText: "Something else entirely"})
	_, fail := drive(f, secondPrompt, 0)
	expectFail(t, fail, TextMismatch)
	if !strings.Contains(fail.Detail, "Something else") {
		t.Errorf("畫面上的字：%q", fail.Detail)
	}
	if f.restoredAt() != -1 {
		t.Error("沒有 Restore")
	}
	if f.uiState().kind != uiIdle {
		t.Error("退回閒著的畫面")
	}
	if len(f.entries) != 3 {
		t.Errorf("對話一則都沒少：%d", len(f.entries))
	}
	log := f.keyLog()
	confirmAt := -1
	for i, k := range log {
		if k == "Enter" {
			confirmAt = i
		}
	}
	for _, k := range log[confirmAt+1:] {
		if k != "Escape" {
			t.Errorf("進確認頁之後只按了 Esc：%q", log)
			break
		}
	}
	if hasKey(log, "1") {
		t.Error("沒有按 1（Restore）")
	}
}

func TestRestoreIsChosenByNumberNotByWhereTheCursorIs(t *testing.T) {
	f := newFakeTUI([]string{promptA, secondPrompt, promptC}, tuiFaults{startOption: 3})
	if _, fail := drive(f, secondPrompt, 0); fail != nil {
		t.Fatal(fail)
	}
	if f.restoredAt() != 1 {
		t.Errorf("游標在別的選項：restored=%d", f.restoredAt())
	}
	f = newFakeTUI([]string{promptA, secondPrompt, promptC}, tuiFaults{hideOptions: true})
	if _, fail := drive(f, secondPrompt, 0); fail != nil {
		t.Fatal(fail)
	}
	if f.restoredAt() != 1 {
		t.Errorf("選項被擠出畫面：restored=%d", f.restoredAt())
	}
}

func TestAMenuThatNeverAppearsTimesOutAndLeavesTheComposerClean(t *testing.T) {
	f := newFakeTUI([]string{promptA, secondPrompt}, tuiFaults{menuDisabled: true})
	_, fail := drive(f, secondPrompt, 0)
	expectFail(t, fail, MenuNotShown)
	if f.composerText() != "" {
		t.Errorf("打進去的 /rewind 被清掉：%q", f.composerText())
	}
	if f.restoredAt() != -1 {
		t.Error("沒有倒回")
	}
}

func TestAMessageNotInTheMenuIsNotFound(t *testing.T) {
	f := newFakeTUI([]string{promptA, secondPrompt}, tuiFaults{})
	_, fail := drive(f, "never sent", 0)
	expectFail(t, fail, NotInMenu)
	if f.uiState().kind != uiIdle {
		t.Error("退回閒著的畫面")
	}
	if f.restoredAt() != -1 {
		t.Error("沒有倒回")
	}
}

func TestABusyComposerIsLeftAlone(t *testing.T) {
	f := newFakeTUI([]string{promptA}, tuiFaults{composer: "half typed"})
	_, fail := drive(f, promptA, 0)
	expectFail(t, fail, ComposerBusy)
	if len(f.keyLog()) != 0 {
		t.Errorf("一個字都不打：%q", f.keyLog())
	}
	if f.composerText() != "half typed" {
		t.Errorf("輸入列不動：%q", f.composerText())
	}
}

func TestTheSameWordsTwiceSkipTheNewerOne(t *testing.T) {
	f := newFakeTUI([]string{promptA, "again", secondPrompt, "again"}, tuiFaults{})
	if _, fail := drive(f, "again", 1); fail != nil {
		t.Fatal(fail)
	}
	if f.restoredAt() != 1 {
		t.Errorf("skip 1：restored=%d", f.restoredAt())
	}
	f = newFakeTUI([]string{promptA, "again", secondPrompt, "again"}, tuiFaults{})
	if _, fail := drive(f, "again", 0); fail != nil {
		t.Fatal(fail)
	}
	if f.restoredAt() != 3 {
		t.Errorf("skip 0：restored=%d", f.restoredAt())
	}
}

func TestARestoreThatDoesNotLeaveTheUIIsUnconfirmed(t *testing.T) {
	f := newFakeTUI([]string{promptA, secondPrompt}, tuiFaults{stuckAfterRestore: true})
	_, fail := drive(f, secondPrompt, 0)
	expectFail(t, fail, Unconfirmed)
}

func TestADroppedPromptClearsItsRefillWithoutRestoring(t *testing.T) {
	f := newFakeTUI([]string{promptA, secondPrompt, promptC}, tuiFaults{composer: "pl"})
	done, fail := (&Driver{Pane: f, Timing: fastTiming}).RewindDropped("pl", nil)
	if fail != nil || !done.PaneCleared {
		t.Fatalf("清掉放回來的原文：%v", fail)
	}
	if f.composerText() != "" {
		t.Errorf("放回來的原文清掉：%q", f.composerText())
	}
	if f.restoredAt() != -1 {
		t.Error("沒按 Restore")
	}
}

func TestADroppedPromptFollowedByRealOnesRewindsToTheNextRealOne(t *testing.T) {
	f := newFakeTUI([]string{promptA, secondPrompt, promptC, "later one"}, tuiFaults{})
	done, fail := (&Driver{Pane: f, Timing: fastTiming}).RewindDropped("pl", &Next{Target: "later one", Skip: 0})
	if fail != nil || !done.PaneCleared {
		t.Fatalf("倒到 later one 之前：%v", fail)
	}
	if f.restoredAt() != 3 {
		t.Errorf("restored=%d", f.restoredAt())
	}
}

func TestAConfirmationThatClosesBeforeRestoreDoesNotGetAStaleOne(t *testing.T) {
	tui := newFakeTUI([]string{promptA, secondPrompt, promptC}, tuiFaults{})
	d := &Driver{Pane: tui, Timing: fastTiming, BeforeRestore: tui.closeConfirmation}
	_, fail := d.Drive(secondPrompt, 0)
	if fail == nil || fail.Kind != ConfirmNotShown {
		t.Fatalf("fail = %v", fail)
	}
	if tui.restoredAt() != -1 {
		t.Fatalf("restored = %d", tui.restoredAt())
	}
	for _, k := range tui.keyLog() {
		if k == "1" {
			t.Fatal("the choice key must not be sent to the screen after the confirmation closed")
		}
	}
}

func TestARaceHookArmedForOnePaneIsNotTakenByAnotherPaneRewindingTheSameWords(t *testing.T) {
	mine := newFakeTUI([]string{promptA, secondPrompt, promptC}, tuiFaults{})
	other := newFakeTUI([]string{promptA, secondPrompt, promptC}, tuiFaults{})
	mineDriver := &Driver{Pane: mine, Timing: fastTiming, BeforeRestore: mine.closeConfirmation}
	otherDriver := &Driver{Pane: other, Timing: fastTiming}
	if _, fail := otherDriver.Drive(secondPrompt, 0); fail != nil {
		t.Fatal(fail)
	}
	if other.restoredAt() != 1 {
		t.Fatalf("other restored = %d", other.restoredAt())
	}
	if _, fail := mineDriver.Drive(secondPrompt, 0); fail == nil || fail.Kind != ConfirmNotShown {
		t.Fatalf("hook pane fail = %v", fail)
	}
	if mine.restoredAt() != -1 {
		t.Fatal("hook pane must not restore")
	}
}
