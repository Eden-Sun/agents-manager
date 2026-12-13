package rewind

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const (
	secondPrompt    = "Second prompt, line one.\nLine two mentions BANANA.\nReply with just OK."
	thirdPrompt     = "Third prompt is deliberately long so that the rewind menu has to truncate it: it talks about cherries, dates, elderberries, figs, grapes, honeydew melons, kiwis, lemons, mangoes, nectarines, oranges, papayas and quinces, and then finally asks you to reply with just OK."
	threeLineTarget = "查\nhttps://docs.google.com/spreadsheets/d/1FAKEfakeFAKEfakeFAKEfakeFAKE0123456789abcdEFGH/edit?gid=4#gid=4\n是我要給錠嵂的，是否合理"
	longURLTarget   = "查  https://docs.google.com/spreadsheets/d/1FAKEfakeFAKEfakeFAKEfakeFAKE0123456789abcdEFGH/edit?gid=4#gid=4  是我要給錠嵂的，是否合理"
	promptA         = "Remember the word APPLE. Reply with just OK."
	promptC         = "Now a third one about CHERRY."
)

func fx(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func longWords() string {
	parts := make([]string, 220)
	for i := range parts {
		parts[i] = fmt.Sprintf("word%d", i)
	}
	return strings.Join(parts, " ") + " reply OK"
}

func thirtyLines() string {
	parts := make([]string, 30)
	for i := range parts {
		parts[i] = fmt.Sprintf("multi line %d of the thirty line prompt", i)
	}
	return strings.Join(parts, "\n") + "\nReply with just OK."
}

func quotedOf(text string) []string {
	return composer.Lines(text)
}

func selectedOf(m Menu) string {
	if m.Selected == nil {
		return "<nil>"
	}
	return *m.Selected
}

func TestTheRealMenuIsReadWithItsCursor(t *testing.T) {
	m, ok := ParseMenu(fx(t, "claude_2.1.280_rewind_menu_current.txt"))
	if !ok || m.Selected != nil {
		t.Fatalf("一開始游標在 (current): ok=%v selected=%s", ok, selectedOf(m))
	}
	m, ok = ParseMenu(fx(t, "claude_2.1.280_rewind_menu_selected_multiline.txt"))
	if !ok || selectedOf(m) != "Second prompt, line one.…" {
		t.Fatalf("多行選單游標: ok=%v selected=%q", ok, selectedOf(m))
	}
	if !EntryMatches(selectedOf(m), secondPrompt) {
		t.Error("多行的只顯示第一行加 …")
	}
	m, ok = ParseMenu(fx(t, "claude_2.1.280_rewind_menu_selected_long_24rows.txt"))
	if !ok {
		t.Fatal("長選單")
	}
	if !EntryMatches(selectedOf(m), longWords()) {
		t.Error("太長的在欄寬截斷加 …")
	}
	if EntryMatches(selectedOf(m), thirdPrompt) {
		t.Error("長選單的游標不是 THIRD")
	}
}

func TestThe2_1_286MenuWithShortOverflowRowsIsRead(t *testing.T) {
	current := fx(t, "claude_2.1.286_rewind_menu_current.txt")
	middle := fx(t, "claude_2.1.286_rewind_menu_middle.txt")
	confirm := fx(t, "claude_2.1.286_rewind_confirm.txt")
	m, ok := ParseMenu(current)
	if !ok || m.Selected != nil {
		t.Fatalf("一開始游標在 (current): ok=%v", ok)
	}
	if !strings.Contains(m.Block, "↑ 23 more") {
		t.Errorf("溢出列：%s", m.Block)
	}
	m, ok = ParseMenu(middle)
	if !ok || selectedOf(m) != "Message 12: reply with just OK." {
		t.Fatalf("游標：ok=%v selected=%q", ok, selectedOf(m))
	}
	if !EntryMatches(selectedOf(m), "Message 12: reply with just OK.") {
		t.Error("游標那一則要對上")
	}
	if EntryMatches(selectedOf(m), "Message 11: reply with just OK.") {
		t.Error("溢出列上面那一則不是游標")
	}
	if !strings.Contains(m.Block, "↑ 18 more") || !strings.Contains(m.Block, "↓ 5 more") {
		t.Errorf("上下溢出列：%s", m.Block)
	}
	first, _ := ParseMenu(current)
	if first.Block == m.Block {
		t.Error("游標移動看得出來")
	}
	if !InRewindUI(current) || !InRewindUI(middle) || !InRewindUI(confirm) {
		t.Error("三個畫面都在 rewind UI 裡")
	}
	if _, ok := ParseMenu(confirm); ok {
		t.Error("確認頁不是選單")
	}
	c, ok := ParseConfirm(confirm)
	if !ok {
		t.Fatal("確認頁")
	}
	if strings.Join(c.Quoted, "\n") != "Message 12: reply with just OK." {
		t.Errorf("不含 (31s ago)：%q", c.Quoted)
	}
	if !ConfirmMatches(c.Quoted, "Message 12: reply with just OK.") {
		t.Error("確認頁要對上")
	}
	if ConfirmMatches(c.Quoted, "Message 11: reply with just OK.") {
		t.Error("別則不該對上")
	}
	if _, ok := ParseConfirm(middle); ok {
		t.Error("選單不是確認頁")
	}
}

func TestHistoryPromptsAndTheConfirmPageAreNotTheMenu(t *testing.T) {
	idle := fx(t, "claude_2.1.280_rewind_idle.txt")
	confirmShort := fx(t, "claude_2.1.280_rewind_confirm_short_multiline.txt")
	if _, ok := ParseMenu(idle); ok {
		t.Error("閒著的畫面不是選單")
	}
	if _, ok := ParseMenu(confirmShort); ok {
		t.Error("確認頁不是選單")
	}
	if _, ok := ParseConfirm(fx(t, "claude_2.1.280_rewind_menu_selected_multiline.txt")); ok {
		t.Error("選單不是確認頁")
	}
	refilled := fx(t, "claude_2.1.280_rewind_restored_composer_refilled.txt")
	cleared := fx(t, "claude_2.1.280_rewind_restored_composer_cleared.txt")
	if InRewindUI(idle) || InRewindUI(refilled) || InRewindUI(cleared) {
		t.Error("閒著的畫面不在 rewind UI")
	}
	if !InRewindUI(fx(t, "claude_2.1.280_rewind_menu_current.txt")) || !InRewindUI(confirmShort) {
		t.Error("選單與確認頁都在 rewind UI")
	}
	if _, ok := ParseMenu(fx(t, "claude_2.1.337_rewind_menu_current.txt")); !ok {
		t.Error("2.1.337 的 /rewind 選單（#2302）")
	}
}

func TestTheRealConfirmPageIsReadAndMatched(t *testing.T) {
	c, ok := ParseConfirm(fx(t, "claude_2.1.280_rewind_confirm_short_multiline.txt"))
	if !ok {
		t.Fatal("確認頁")
	}
	want := []string{"Second prompt, line one.", "Line two mentions BANANA.", "Reply with just OK."}
	if strings.Join(c.Quoted, "\n") != strings.Join(want, "\n") {
		t.Errorf("不含 (42s ago)：%q", c.Quoted)
	}
	if !ConfirmMatches(c.Quoted, secondPrompt) {
		t.Error("整則要對上")
	}
	if ConfirmMatches(c.Quoted, thirdPrompt) {
		t.Error("THIRD 不該對上")
	}
	if ConfirmMatches(c.Quoted, "Second prompt, line one.") {
		t.Error("畫面比目標多：不是同一則")
	}
}

func TestATruncatedConfirmPageMatchesByPrefixOnlyWhenItIsLongEnough(t *testing.T) {
	c, ok := ParseConfirm(fx(t, "claude_2.1.280_rewind_confirm_truncated_4_lines_24rows.txt"))
	if !ok || len(c.Quoted) != 4 {
		t.Fatalf("確認頁 4 行：ok=%v %q", ok, c.Quoted)
	}
	if !ConfirmMatches(c.Quoted, thirtyLines()) {
		t.Error("前 4 行要對上 30 行的原文")
	}
	c, ok = ParseConfirm(fx(t, "claude_2.1.280_rewind_confirm_truncated_long_24rows.txt"))
	if !ok {
		t.Fatal("長確認頁")
	}
	if !ConfirmMatches(c.Quoted, longWords()) {
		t.Error("折行不算差異")
	}
	short := []string{"multi line 0 of the thirty line prompt", "multi line 1 of the thirty line prompt"}
	if ConfirmMatches(short, thirtyLines()) {
		t.Error("兩行的前綴不算截斷")
	}
}

func TestANarrowPaneConfirmCutWithAnEllipsisMatchesByPrefix(t *testing.T) {
	for _, tc := range []struct {
		file string
		cols int
	}{
		{"claude_2.1.332_rewind_confirm_cut_40cols.txt", 40},
		{"claude_2.1.332_rewind_confirm_cut_60cols.txt", 60},
	} {
		c, ok := ParseConfirm(fx(t, tc.file))
		if !ok {
			t.Fatalf("%d 欄：確認頁", tc.cols)
		}
		if len(c.Quoted) != 3 {
			t.Fatalf("%d 欄：%q", tc.cols, c.Quoted)
		}
		if !strings.HasSuffix(c.Quoted[len(c.Quoted)-1], "…") {
			t.Errorf("%d 欄：最後一行要帶 …", tc.cols)
		}
		if !ConfirmMatches(c.Quoted, longURLTarget) {
			t.Errorf("%d 欄的截斷頁要對得上", tc.cols)
		}
	}
}

func TestAWidePaneConfirmWithALoneEllipsisLineMatchesTheThreeLineTarget(t *testing.T) {
	c, ok := ParseConfirm(fx(t, "claude_2.1.33x_rewind_confirm_wide_cut_mark.txt"))
	if !ok {
		t.Fatal("確認頁")
	}
	if len(c.Quoted) != 3 || c.Quoted[2] != "…" {
		t.Fatalf("寬 pane 確認頁：%q", c.Quoted)
	}
	if !ConfirmMatches(c.Quoted, threeLineTarget) {
		t.Error("三行目標要對上")
	}
	otherURL := strings.Replace(threeLineTarget, "1FAKEfakeFAKEfakeFAKEfakeFAKE", "1OTHERotherOTHERotherOTHER", 1)
	if ConfirmMatches(c.Quoted, otherURL) {
		t.Error("網址不同就不是同一則")
	}
	if ConfirmMatches([]string{"查", "…"}, threeLineTarget) {
		t.Error("只剩一個字的前綴不算")
	}
}

func TestTheWidePaneMenuEntryShowsTheFirstLineAndMatches(t *testing.T) {
	var entry string
	for _, l := range strings.Split(fx(t, "claude_2.1.33x_rewind_menu_wide_cut_mark.txt"), "\n") {
		if x := strings.TrimSpace(l); strings.HasPrefix(x, "查") {
			entry = x
			break
		}
	}
	if entry != "查 …" {
		t.Fatalf("選單列：%q", entry)
	}
	if !EntryMatches(entry, threeLineTarget) {
		t.Error("第一行對上")
	}
	if EntryMatches(entry, "嗨\n是我要給錠嵂的") {
		t.Error("第一行不同")
	}
}

func TestTheConfirmNoteAloneIdentifiesTheConfirmPage(t *testing.T) {
	screen := "  Rewind\n\n  Restore to the point before you sent this message:\n\n  │ 查\n  │ …\n  │ (1m ago)\n\n  The conversation goes back to before this message.\n  The code will be unchanged.\n"
	c, ok := ParseConfirm(screen)
	if !ok {
		t.Fatal("只看得到說明句也要認得出")
	}
	if strings.Join(c.Quoted, "\n") != "查\n…" {
		t.Errorf("%q", c.Quoted)
	}
	if ConfirmMatches(c.Quoted, threeLineTarget) {
		t.Error("前綴只有一個字")
	}
}

func TestAFullConfirmPageStillMatchesTheWholeMessage(t *testing.T) {
	c, ok := ParseConfirm(fx(t, "claude_2.1.332_rewind_confirm_full_80cols.txt"))
	if !ok {
		t.Fatal("確認頁")
	}
	if !ConfirmMatches(c.Quoted, longURLTarget) {
		t.Error("80 欄整則要對上")
	}
}

func TestTheNarrowPaneMenuEntryMatchesTheLongURLTarget(t *testing.T) {
	screen := fx(t, "claude_2.1.332_rewind_menu_cut_60cols.txt")
	var entry string
	for _, l := range strings.Split(screen, "\n") {
		if x := strings.TrimSpace(l); strings.HasPrefix(x, "查") {
			entry = x
			break
		}
	}
	if !strings.HasSuffix(entry, "…") {
		t.Fatalf("選單列：%q", entry)
	}
	if !EntryMatches(entry, longURLTarget) {
		t.Error("選單上的同一則要對得上")
	}
	if _, ok := ParseMenu(screen); !ok {
		t.Error("選單要讀得到")
	}
}

func TestACutMarkDoesNotMakeAShortOrDifferentPrefixMatch(t *testing.T) {
	if ConfirmMatches([]string{"查…"}, longURLTarget) {
		t.Error("前綴只有一個字")
	}
	if ConfirmMatches([]string{"查  https://docs.g…"}, "查  https://docs.google.com/spreadsheets/d/x  別的內容") {
		t.Error("前綴 24 字以內")
	}
	other := "查詢  https://docs.google.com/spreadsheets/d/1FAKEfakeFAKEfakeFAKEfakeFAKE0123456789abcdEFGH/edit?gid=4#gid=4  是我要給錠嵂的"
	if ConfirmMatches([]string{"查  https://docs.google.com/spreadsheets/d/1FAKEf…"}, other) {
		t.Error("首行不同")
	}
	if ConfirmMatches([]string{"查  https://docs.google.com/spreadsheets/d/1FAKEfakeFAKEfakeFAKEfakeFAKE0123…"}, "查  https://docs.google.com/spreadsheets/d/1FAKEfakeFAKEfakeFAKEfakeFAKE9999") {
		t.Error("截斷前的字已經不同")
	}
}

func TestAConfirmPageWhoseOptionsAreCutOffIsStillRead(t *testing.T) {
	screen := fx(t, "claude_2.1.280_rewind_confirm_options_cut_off_14rows.txt")
	c, ok := ParseConfirm(screen)
	if !ok {
		t.Fatal("確認頁")
	}
	if !ConfirmMatches(c.Quoted, secondPrompt) {
		t.Error("原文要讀得到")
	}
	if _, ok := ParseMenu(screen); ok {
		t.Error("不是選單")
	}
	if !InRewindUI(screen) {
		t.Error("在 rewind UI 裡")
	}
}

func TestTheRefilledComposerIsSeenAndCleared(t *testing.T) {
	text, ok := composer.ComposerText("claude", fx(t, "claude_2.1.280_rewind_restored_composer_refilled.txt"))
	if !ok || !strings.Contains(Squash(thirdPrompt), Squash(text)) {
		t.Errorf("回填的輸入列：ok=%v %q", ok, text)
	}
	if _, ok := composer.ComposerText("claude", fx(t, "claude_2.1.280_rewind_restored_composer_cleared.txt")); ok {
		t.Error("清掉的輸入列是空的")
	}
	tail, ok := composer.ComposerText("claude", fx(t, "claude_2.1.280_rewind_restored_composer_tail_14rows.txt"))
	if !ok || !strings.Contains(Squash(thirtyLines()), Squash(tail)) {
		t.Errorf("只看得到尾巴：ok=%v %q", ok, tail)
	}
	if InRewindUI(fx(t, "claude_2.1.280_rewind_restored_composer_tail_14rows.txt")) {
		t.Error("尾巴的畫面不在 rewind UI")
	}
}

func TestADimSuggestionIsAnEmptyComposerButTypedTextIsNot(t *testing.T) {
	suggestion := fx(t, "claude-2.1.280-prompt-suggestion.ansi")
	if !strings.Contains(suggestion, "\x1b[2mInitialize git") {
		t.Fatal("fixture 形狀變了")
	}
	if _, ok := composer.ComposerText("claude", composer.PlainWithoutHints("claude", suggestion)); ok {
		t.Error("建議句＝空的輸入列")
	}
	agm := strings.Replace(suggestion, "Initialize git", "重建 release 並重啟 daemon", 1)
	if _, ok := composer.ComposerText("claude", composer.PlainWithoutHints("claude", agm)); ok {
		t.Error("中文建議句也是 dim 的，要當成空的")
	}
	typed := strings.Replace(suggestion, "\x1b[2mInitialize git", "Initialize git", 1)
	if _, ok := composer.ComposerText("claude", composer.PlainWithoutHints("claude", typed)); !ok {
		t.Error("非 dim＝打的字")
	}
	if strings.Contains(composer.PlainWithoutHints("claude", suggestion), "\x1b") {
		t.Error("判讀用的畫面沒有樣式碼")
	}
}

func TestSquashIgnoresWhitespaceAndImagePlaceholders(t *testing.T) {
	if got := Squash("a b\n c"); got != "abc" {
		t.Errorf("%q", got)
	}
	if got := Squash("look [Image #1] here [Image #12]"); got != "lookhere" {
		t.Errorf("%q", got)
	}
	if got := Squash("[Image #x] stays"); got != "[Image#x]stays" {
		t.Errorf("%q", got)
	}
}

func attachmentPrompt(text string, paths ...string) string {
	header := "附加圖片（請讀取這個檔案來查看）："
	if len(paths) != 1 {
		header = "附加圖片（請讀取這些檔案來查看）："
	}
	prefix := ""
	if text != "" {
		prefix = text + "\n\n"
	}
	return prefix + header + "\n" + strings.Join(paths, "\n")
}

func TestAttachmentConfirmRequiresIdentityWhenPathsAreHidden(t *testing.T) {
	for _, paths := range [][]string{
		{"/project/.agents-manager/attachments/a.png"},
		{"/project/.agents-manager/attachments/a.png", "/project/.agents-manager/attachments/b.png"},
	} {
		for _, body := range []string{"saw this 所以這是包含 self-host的吧", "first line\nsecond line"} {
			target := attachmentPrompt(body, paths...)
			var header string
			for _, l := range strings.Split(target, "\n") {
				if strings.HasPrefix(l, "附加圖片") {
					header = l
					break
				}
			}
			markers := "[Image #1][Image #12]"
			if len(paths) == 1 {
				markers = "[Image #1]"
			}
			if ConfirmMatches(quotedOf(markers+body+"\n\n"+header), target) {
				t.Errorf("路徑沒顯示：不能只靠文字對上")
			}
			if !ConfirmMatches(quotedOf(markers+target), target) {
				t.Error("整則含路徑要對上")
			}
			if ConfirmMatches(quotedOf(markers+strings.ReplaceAll(body, " ", "\n")+"\n"+header), target) {
				t.Error("斷行不同不算同一則")
			}
			wrong := []string{
				markers + body + " extra\n\n" + header,
				markers + string([]rune(body)[:4]) + "\n\n" + header,
				markers + body + "\n\n" + header + "\n/other.png",
			}
			for _, w := range wrong {
				if ConfirmMatches(quotedOf(w), target) {
					t.Errorf("不該對上：%q", w)
				}
			}
		}
	}
}

func TestImageOnlyConfirmationRequiresCompleteAttachmentIdentity(t *testing.T) {
	paths := []string{"/project/.agents-manager/attachments/a.png", "/project/.agents-manager/attachments/b.png"}
	for count := 1; count <= 2; count++ {
		target := attachmentPrompt("", paths[:count]...)
		first := strings.Split(target, "\n")[0]
		if !EntryMatches("[Image #1]"+first+"…", target) {
			t.Errorf("%d 張：選單項目要對上", count)
		}
		if !ConfirmMatches(quotedOf("[Image #1][Image #2]"+target), target) {
			t.Errorf("%d 張：整則要對上", count)
		}
		if ConfirmMatches(quotedOf(first), target) {
			t.Errorf("%d 張：只有標題行不算", count)
		}
		if ConfirmMatches(quotedOf(strings.Replace(target, "a.png", "other.png", 1)), target) {
			t.Errorf("%d 張：路徑不同", count)
		}
		if ConfirmMatches(quotedOf("[Image #1]\n\n"+first+"\n/project/.agents-manager/attachments/"), target) {
			t.Errorf("%d 張：路徑不完整", count)
		}
	}
	if ConfirmMatches(quotedOf(attachmentPrompt("", paths[:1]...)), attachmentPrompt("", paths...)) {
		t.Error("少一張不算")
	}
	if ConfirmMatches(quotedOf("[Image #1]"), "") {
		t.Error("空目標不算")
	}
	if ConfirmMatches(quotedOf(attachmentPrompt("", paths[1], paths[0])), attachmentPrompt("", paths...)) {
		t.Error("路徑順序不同不算")
	}
}

func TestAttachmentNormalizationPreservesLiteralHeadingsAndLongBodyGuards(t *testing.T) {
	target := attachmentPrompt("first\nsecond\nthird\nfourth\nfifth", "/project/a.png")
	if ConfirmMatches(quotedOf("[Image #1]first\nsecond\nthird\nfourth"), target) {
		t.Error("長的本文只到第四行不算")
	}
	if ConfirmMatches(quotedOf("[Image #1]first\nsecond\nthird"), target) {
		t.Error("長的本文只到第三行不算")
	}
	literal := "hello\n\n附加圖片（請讀取這個檔案來查看）：\nthis is prose"
	if ConfirmMatches(quotedOf("hello\n\n附加圖片（請讀取這個檔案來查看）："), literal) {
		t.Error("正文裡的標題不是附件")
	}
	if ConfirmMatches(quotedOf("hello\n\n附加圖片（請讀取這個檔案來查看）：\n/other.png"), "hello") {
		t.Error("沒有附件的目標不該用附件比對")
	}
	target = attachmentPrompt("hello", "/project/a.png", "/project/b.png")
	if ConfirmMatches(quotedOf("hello\n\n附加圖片（請讀取這些檔案來查看）：\n/project/a.png"), target) {
		t.Error("路徑不完整不算")
	}
}

func TestComposerCASOnlyNormalizesCRLFLineEndings(t *testing.T) {
	if !SameComposer("first\r\nsecond", "first\nsecond") {
		t.Error("CRLF 與 LF 視為同一行尾")
	}
	if SameComposer("a  b", "a b") {
		t.Error("空白不同就不同")
	}
	if SameComposer("look [Image #1]", "look") {
		t.Error("佔位不同就不同")
	}
}

func TestTheMenuWithOnlyALowercaseFooterIsStillTheRewindMenu(t *testing.T) {
	for _, footer := range []string{"Enter to continue · Esc to cancel", "enter to continue · esc to cancel"} {
		screen := "   Rewind\n\n   ❯ (current)\n\n   " + footer + "\n"
		if m, ok := ParseMenu(screen); !ok || m.Selected != nil {
			t.Errorf("footer %q: ok=%v selected=%s", footer, ok, selectedOf(m))
		}
	}
}
