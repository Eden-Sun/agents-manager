package rewind

import (
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

func agyDriver(p Pane) *Driver {
	return &Driver{Pane: p, Timing: fastTiming}
}

func failKindOf(f *Fail) FailKind {
	if f == nil {
		return ""
	}
	return f.Kind
}

func agyPressedEnter(a *fakeAgy) bool {
	for _, k := range a.Log() {
		if k == "Enter" {
			return true
		}
	}
	return false
}

func agyCount(log []string, key string) int {
	n := 0
	for _, k := range log {
		if k == key {
			n++
		}
	}
	return n
}

func agyPlain(raw string) string {
	return composer.PlainWithoutHints(AgyKind, raw)
}

func TestAgyChatOnlyMenuParsesEntriesAndTheCurrentCursor(t *testing.T) {
	s := agyPlain(fx(t, "agy_1.5.23_rewind_chat_only_menu.txt"))
	if !AgyUIOpen(s) {
		t.Fatal("ui not open")
	}
	m := AgyParseMenu(s)
	if m == nil || !m.ChatOnly {
		t.Fatal("menu")
	}
	if !m.Cursor.current {
		t.Fatalf("cursor = %+v, want (current)", m.Cursor)
	}
	if len(m.Entries) != 3 {
		t.Fatalf("entries = %q", m.Entries)
	}
	if !strings.HasPrefix(m.Entries[1], "first line X second line Y") {
		t.Fatalf("entries = %q", m.Entries)
	}
}

func TestAgyAShortScreenStillShowsTheCursorEntry(t *testing.T) {
	m := AgyParseMenu(agyPlain(fx(t, "agy_1.5.23_rewind_chat_only_60x16.txt")))
	if m == nil || !m.ChatOnly {
		t.Fatal("menu")
	}
	if m.Cursor.current || m.Cursor.index != 0 {
		t.Fatalf("cursor = %+v, want entry 0", m.Cursor)
	}
	if got, _ := m.CursorText(); got != "create a file a.txt containing ONE, then reply only: done1" {
		t.Fatalf("cursor text = %q", got)
	}
}

const agyLongTarget = "create a file a.txt containing ONE, then reply only: done1這是一則很長的中文訊息，用來看選單在超過寬度時怎麼截斷：一二三四五六七八九十一二三四五六七八九十一二三四五六七八\n九十一二三四五六七八九十一二三四五六七八九十結尾。只回\nok3"

func TestAgyATruncatedEntryMatchesOnlyTheFullTextItStarts(t *testing.T) {
	m := AgyParseMenu(agyPlain(fx(t, "agy_1.5.23_rewind_chat_only_cherry.txt")))
	if m == nil {
		t.Fatal("menu")
	}
	var shown string
	for _, e := range m.Entries {
		if strings.HasSuffix(e, "...") {
			shown = e
			break
		}
	}
	if shown == "" {
		t.Fatal("truncated entry")
	}
	if !agyEntryMatches(shown, agyLongTarget) {
		t.Fatal("prefix should match")
	}
	if agyEntryMatches(shown, "create a file a.txt containing TWO") {
		t.Fatal("other text must not match")
	}
	if agyEntryMatches("first line X second line Y, reply only ok4", "first line X second line Y, reply only ok5") {
		t.Fatal("没截斷就要整段相同")
	}
	if !agyEntryMatches("first line X second line Y, reply only ok4", "first line X\nsecond line Y, reply only ok4") {
		t.Fatal("換行當空白")
	}
}

func TestAgyTheDangerousSlashRewindMenuIsOpenButNotChatOnly(t *testing.T) {
	s := agyPlain(fx(t, "agy_1.5.23_slash_rewind_DANGEROUS_restores_files.txt"))
	if !AgyUIOpen(s) {
		t.Fatal("ui not open")
	}
	m := AgyParseMenu(s)
	if m == nil || m.ChatOnly {
		t.Fatal("/rewind 的選單不是 chat only，絕不能按 Enter")
	}
}

func TestAgyTheHintIsNotAMenuAndTheComposerIsEmpty(t *testing.T) {
	s := agyPlain(fx(t, "agy_1.5.23_rewind_hint_after_one_esc.txt"))
	if AgyUIOpen(s) {
		t.Fatal("hint is not a menu")
	}
	if !strings.Contains(s, AgyHint) {
		t.Fatal("hint missing")
	}
	if _, has := AgyComposerText(s); has {
		t.Fatal("composer should be empty")
	}
}

func TestAgyARestoredMultilineComposerReadsBackWhole(t *testing.T) {
	s := agyPlain(fx(t, "agy_1.5.23_rewind_done_multiline_composer.txt"))
	if AgyUIOpen(s) {
		t.Fatal("ui open")
	}
	text, has := AgyComposerText(s)
	if !has {
		t.Fatal("composer")
	}
	if Squash(text) != Squash("first line X\nsecond line Y, reply only ok4") {
		t.Fatalf("text = %q", text)
	}
}

func TestAgyATimeThatMovesOnItsOwnIsNotAStep(t *testing.T) {
	a := newFakeAgy([]string{"one", "two"}, "")
	a.key("Escape")
	a.key("Escape")
	first := AgyParseMenu(mustRead(t, a))
	second := AgyParseMenu(mustRead(t, a))
	if first == nil || second == nil {
		t.Fatal("menu")
	}
	if first.Cursor != second.Cursor {
		t.Fatal("cursor moved")
	}
	if first.Block != second.Block {
		t.Fatal("只有 (Nm ago) 變了，不算游標動")
	}
}

func mustRead(t *testing.T, p Pane) string {
	t.Helper()
	s, err := p.Read()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAgyASingleExpectedMatchWithVisibleOlderEntrySkipsExtraUpDown(t *testing.T) {
	a := newFakeAgy([]string{"one", "two", "three"}, "")
	done, f := agyDriver(a).AgyDrive("two", 0, 1)
	if f != nil {
		t.Fatalf("rewind: %v", f)
	}
	if !done.PaneCleared {
		t.Fatal("pane not cleared")
	}
	log := a.Log()
	if agyCount(log, "Up") != 2 || agyCount(log, "Down") != 0 {
		t.Fatalf("畫面上已有較舊的 one，不需多按 Up/Down 試探：%v", log)
	}
	if a.Composer() != "" {
		t.Fatalf("composer = %q", a.Composer())
	}
}

func TestAgyASingleExpectedFirstMessageIsRefusedWithoutEnter(t *testing.T) {
	a := newFakeAgy([]string{"one", "two"}, "")
	_, f := agyDriver(a).AgyDrive("one", 0, 1)
	if failKindOf(f) != FirstMessage {
		t.Fatalf("fail = %v", f)
	}
	if agyPressedEnter(a) {
		t.Fatal("pressed Enter")
	}
}

func TestAgyASixtyLineRefillNeedsACapThatCountsItsLines(t *testing.T) {
	var rows []string
	for i := 1; i <= 60; i++ {
		rows = append(rows, "row "+strconv.Itoa(i))
	}
	text := strings.Join(rows, "\n")
	a := newFakeAgy(nil, text)
	ok, f := agyDriver(a).AgyClearAll(1)
	if f != nil || ok {
		t.Fatalf("一行的上限清不掉六十行: ok=%v f=%v", ok, f)
	}
	b := newFakeAgy(nil, text)
	ok, f = agyDriver(b).AgyClearAll(60)
	if f != nil || !ok {
		t.Fatalf("clear 60: ok=%v f=%v", ok, f)
	}
	if b.Composer() != "" {
		t.Fatalf("composer = %q", b.Composer())
	}
}

func TestAgyASingleHiddenLineIsAWindowAsWell(t *testing.T) {
	c := AgyComposerOf("────────────────────\n> ↑ 1 more lines\n  row 2\n  row 3\n────────────────────\n")
	if c == nil || !c.Windowed || c.Lines != 3 {
		t.Fatalf("composer = %+v", c)
	}
	c = AgyComposerOf("────────────────────\n> ↑ 1 more line\n  row 2\n  row 3\n────────────────────\n")
	if c == nil || !c.Windowed {
		t.Fatal("單數的標記也是捲動")
	}
	if c.Lines != 3 || c.Text != "row 2\nrow 3" {
		t.Fatalf("composer = %+v", c)
	}
}

func TestAgyAWindowedComposerReportsItsHiddenLinesAndMatchesAContiguousPart(t *testing.T) {
	var rows []string
	for i := 1; i <= 60; i++ {
		rows = append(rows, "row "+strconv.Itoa(i))
	}
	target := strings.Join(rows, "\n")
	c := AgyComposerOf("────────────────────\n> ↑ 58 more lines\n  row 59\n  row 60\n────────────────────\n")
	if c == nil || !c.Windowed || c.Lines != 60 || c.Text != "row 59\nrow 60" {
		t.Fatalf("composer = %+v", c)
	}
	if !AgyRefillMatches(c, target) {
		t.Fatal("contiguous part should match")
	}
	if AgyRefillMatches(c, "row 1") {
		t.Fatal("看得到的不是目標的連續一段")
	}
	whole := AgyComposerOf("────────────────────\n> row 1\n  row 2\n────────────────────\n")
	if whole == nil || whole.Windowed {
		t.Fatal("not windowed")
	}
	if !AgyRefillMatches(whole, "row 1\nrow 2") {
		t.Fatal("whole should match")
	}
	if AgyRefillMatches(whole, "row 1") {
		t.Fatal("沒截斷就要整段相同")
	}
}

const (
	agyAttText   = "Look at the attached image, then reply only: done4"
	agyAttHeader = "附加圖片（請讀取這個檔案來查看）："
	agyAttPath   = "/home/u/scratch/proof.png"
	agyTextCut   = "Look at the attached image, then reply only: done4 and more..."
)

func agyDelivered() string {
	return agyAttText + "\n\n" + agyAttHeader + "\n" + agyAttPath
}

func TestAgyAMenuRowWithTheHeaderButNoPathMatchesItsBodyOnly(t *testing.T) {
	row := agyAttText + "  " + agyAttHeader
	if !agyEntryMatches(row, agyDelivered()) {
		t.Fatal("entry")
	}
	if !AgyBodyHit(row, agyDelivered()) {
		t.Fatal("body hit")
	}
	if agyEntryMatches(agyAttText+" more  "+agyAttHeader, agyDelivered()) {
		t.Fatal("正文不同不算")
	}
}

func TestAgyATruncatedMenuRowMatchesWhenItsVisiblePartAgreesWithTheBodyAndHeader(t *testing.T) {
	cutInHeader := agyAttText + "  附加圖片（請讀取..."
	if !agyEntryMatches(cutInHeader, agyDelivered()) {
		t.Fatal("entry")
	}
	if !AgyBodyHit(cutInHeader, agyDelivered()) {
		t.Fatal("body hit")
	}
	if agyEntryMatches(agyAttText+" x  附加圖片（請讀取...", agyDelivered()) {
		t.Fatal("正文不同不算")
	}
	if agyEntryMatches("Look at the attached im...", agyDelivered()) {
		t.Fatal("正文沒看全，驗不了")
	}
	if AgyBodyHit(agyTextCut, agyDelivered()) {
		t.Fatal("純文字被截的列不是附圖那則")
	}
}

func TestAgyAMenuRowThatShowsAPathMustShowTheSameOne(t *testing.T) {
	if !agyEntryMatches(agyAttText+"  "+agyAttHeader+" "+agyAttPath, agyDelivered()) {
		t.Fatal("same path")
	}
	other := agyAttText + "  " + agyAttHeader + " /home/u/scratch/other.png"
	if agyEntryMatches(other, agyDelivered()) {
		t.Fatal("different path must not match")
	}
	if !AgyBodyHit(other, agyDelivered()) {
		t.Fatal("同正文不同附件：數得到")
	}
}

func TestAgyAHeaderOnlyTargetIsAcceptedOnlyWithTheSamePath(t *testing.T) {
	only := agyAttHeader + "\n" + agyAttPath
	if !agyEntryMatches(agyAttHeader+" "+agyAttPath, only) {
		t.Fatal("same path")
	}
	if agyEntryMatches(agyAttHeader, only) {
		t.Fatal("沒有正文也沒有路徑：拒絕")
	}
	if AgyBodyHit(agyAttHeader, only) {
		t.Fatal("body hit should be refused")
	}
}

func TestAgyAPlainMessageWithTheSameBodyIsCountedButIsNotTheAttachment(t *testing.T) {
	if !AgyBodyHit(agyAttText, agyDelivered()) {
		t.Fatal("counted")
	}
	if agyEntryMatches(agyAttText, agyDelivered()) {
		t.Fatal("not the attachment")
	}
	if !AgySentMatches(agyAttText, agyDelivered()) {
		t.Fatal("sent plain counts")
	}
	if !AgySentMatches(agyDelivered(), agyDelivered()) {
		t.Fatal("sent self")
	}
	if AgySentMatches(agyDelivered(), agyAttText) {
		t.Fatal("附件訊息不算成純文字的那句")
	}
	if !agyEntryMatches(agyAttText, agyAttText) {
		t.Fatal("plain entry")
	}
}

func TestAgyTheRealAttachmentFixturesMatchTheDriverRules(t *testing.T) {
	m := AgyParseMenu(agyPlain(fx(t, "agy_1.5.23_rewind_attachment_menu.txt")))
	if m == nil {
		t.Fatal("選單 fixture 解得出來")
	}
	row, ok := m.CursorText()
	if !ok {
		t.Fatal("游標在附圖那則")
	}
	if !agyEntryMatches(row, agyDelivered()) {
		t.Fatalf("真機列：%q", row)
	}
	if !AgyBodyHit(row, agyDelivered()) {
		t.Fatal("body hit")
	}
	c := AgyComposerOf(agyPlain(fx(t, "agy_1.5.23_rewind_attachment_composer.txt")))
	if c == nil {
		t.Fatal("輸入框 fixture")
	}
	lines := strings.Split(c.Text, "\n")
	path := lines[len(lines)-1]
	want := agyAttText + "\n\n" + agyAttHeader + "\n" + path
	if c.Text != want {
		t.Fatalf("真機：Enter 後輸入框是整段原文（正文＋提示＋路徑）: %q", c.Text)
	}
	if !AgyRefillMatches(c, want) {
		t.Fatal("refill")
	}
}

func TestAgySameWholeComparesEveryLineNotJustTheFirst(t *testing.T) {
	if !AgySameWhole("a\nb", "a b") {
		t.Fatal("a b")
	}
	if AgySameWhole("a\nb", "a\nc") {
		t.Fatal("a c")
	}
	if AgySameWhole("", "") {
		t.Fatal("empty")
	}
}

func TestAgyRewindsToTheMiddleAndClearsTheRefillWithCtrlU(t *testing.T) {
	a := newFakeAgy([]string{"one", "two", "three"}, "")
	done, f := agyDriver(a).AgyDrive("two", 0, 1)
	if f != nil {
		t.Fatalf("rewind: %v", f)
	}
	if !done.PaneCleared {
		t.Fatal("pane not cleared")
	}
	if got := a.Entries(); len(got) != 1 || got[0] != "one" {
		t.Fatalf("entries = %q", got)
	}
	if a.Composer() != "" {
		t.Fatal("composer")
	}
	log := a.Log()
	if agyCount(log, "ctrl+c") != 0 {
		t.Fatal("絕不送 ctrl+c")
	}
	for _, k := range log {
		if strings.Contains(k, "rewind") {
			t.Fatal("絕不送 /rewind")
		}
	}
}

func TestAgyTheDangerousMenuIsRefusedAndEnterIsNeverPressed(t *testing.T) {
	a := newFakeAgyWith([]string{"one", "two"}, "", true)
	_, f := agyDriver(a).AgyDrive("two", 0, 1)
	if failKindOf(f) != MenuNotShown {
		t.Fatalf("fail = %v", f)
	}
	if agyPressedEnter(a) {
		t.Fatal("/rewind 的選單絕不按 Enter")
	}
	if len(a.Entries()) != 2 {
		t.Fatal("什麼都沒倒")
	}
}

func TestAgyTheFirstMessageIsRefusedWithANewReason(t *testing.T) {
	a := newFakeAgy([]string{"one", "two"}, "")
	_, f := agyDriver(a).AgyDrive("one", 0, 1)
	if failKindOf(f) != FirstMessage {
		t.Fatalf("fail = %v", f)
	}
	if agyPressedEnter(a) {
		t.Fatal("pressed Enter")
	}
	if len(a.Entries()) != 2 {
		t.Fatal("entries changed")
	}
}

func TestAgyACountMismatchBetweenMenuAndRecordRefuses(t *testing.T) {
	a := newFakeAgy([]string{"same", "x", "same"}, "")
	_, f := agyDriver(a).AgyDrive("same", 0, 3)
	if failKindOf(f) != NotInMenu {
		t.Fatalf("fail = %v", f)
	}
	if agyPressedEnter(a) {
		t.Fatal("pressed Enter")
	}
}

func TestAgyDuplicatesPickTheOneAtTheRightDepth(t *testing.T) {
	a := newFakeAgy([]string{"same", "x", "same"}, "")
	if _, f := agyDriver(a).AgyDrive("same", 0, 2); f != nil {
		t.Fatalf("rewind: %v", f)
	}
	if got := a.Entries(); len(got) != 2 || got[0] != "same" || got[1] != "x" {
		t.Fatalf("最新的那則被倒掉: %q", got)
	}
	b := newFakeAgy([]string{"same", "x", "same", "y"}, "")
	_, f := agyDriver(b).AgyDrive("same", 1, 2)
	if failKindOf(f) != FirstMessage {
		t.Fatalf("skip=1 的目標是最舊的那則＝第一則: %v", f)
	}
}

func TestAgyAMissingTargetIsNotInMenuAndNothingIsPressedButEscape(t *testing.T) {
	a := newFakeAgy([]string{"one", "two"}, "")
	_, f := agyDriver(a).AgyDrive("never sent", 0, 1)
	if failKindOf(f) != NotInMenu {
		t.Fatalf("fail = %v", f)
	}
	if agyPressedEnter(a) {
		t.Fatal("pressed Enter")
	}
	for _, k := range a.Log() {
		if k != "Escape" && k != "Up" && k != "Down" {
			t.Fatalf("unexpected key %q", k)
		}
	}
}

func TestAgyABusyComposerOrOpenMenuIsLeftAlone(t *testing.T) {
	a := newFakeAgy([]string{"one", "two"}, "typing")
	_, f := agyDriver(a).AgyDrive("two", 0, 1)
	if failKindOf(f) != ComposerBusy {
		t.Fatalf("fail = %v", f)
	}
	if len(a.Log()) != 0 {
		t.Fatal("keys sent")
	}
	b := newFakeAgy([]string{"one", "two"}, "")
	b.menuOpen = true
	b.menu = 1
	_, f = agyDriver(b).AgyDrive("two", 0, 1)
	if failKindOf(f) != UiBusy {
		t.Fatalf("fail = %v", f)
	}
	if len(b.Log()) != 0 {
		t.Fatal("keys sent")
	}
}

func TestAgyTheHintLeftOverFromAnEarlierPressOpensTheMenuOnTheFirstEscape(t *testing.T) {
	a := newFakeAgy([]string{"one", "two"}, "")
	a.hint = true
	done, f := agyDriver(a).AgyDrive("two", 0, 1)
	if f != nil {
		t.Fatalf("rewind: %v", f)
	}
	if !done.PaneCleared {
		t.Fatal("pane not cleared")
	}
	if agyCount(a.Log(), "Escape") != 1 {
		t.Fatalf("只按一下: %v", a.Log())
	}
}

type agyExpiringHintPane struct {
	inner   *fakeAgy
	batches [][]string
}

func (p *agyExpiringHintPane) Read() (string, error) {
	p.inner.mu.Lock()
	p.inner.hint = false
	p.inner.mu.Unlock()
	return p.inner.Read()
}

func (p *agyExpiringHintPane) SendText(text string) error {
	return p.inner.SendText(text)
}

func (p *agyExpiringHintPane) SendKeys(keys []string) error {
	p.batches = append(p.batches, append([]string(nil), keys...))
	return p.inner.SendKeys(keys)
}

func TestAgyOpeningWithoutHintSendsDoubleEscapeInOneBatchSoRemoteLatencyCannotExpireIt(t *testing.T) {
	p := &agyExpiringHintPane{inner: newFakeAgy([]string{"one", "two"}, "")}
	done, f := agyDriver(p).AgyDrive("two", 0, 1)
	if f != nil {
		t.Fatalf("remote double-Escape in one batch opens menu: %v", f)
	}
	if !done.PaneCleared {
		t.Fatal("pane not cleared")
	}
	if len(p.batches) == 0 || len(p.batches[0]) != 2 || p.batches[0][0] != "Escape" || p.batches[0][1] != "Escape" {
		t.Fatalf("first batch = %v", p.batches)
	}
}

func TestAgyAMultilineRefillIsClearedLineByLine(t *testing.T) {
	a := newFakeAgy([]string{"one", "first\nsecond"}, "")
	done, f := agyDriver(a).AgyDrive("first\nsecond", 0, 1)
	if f != nil {
		t.Fatalf("rewind: %v", f)
	}
	if !done.PaneCleared {
		t.Fatal("pane not cleared")
	}
	if a.Composer() != "" {
		t.Fatal("composer")
	}
	if agyCount(a.Log(), "ctrl+u") != 2 {
		t.Fatalf("兩行，每行一下: %v", a.Log())
	}
}

func TestAgyClearAllClearsOneLineWithOneCtrlUAndNeverCtrlC(t *testing.T) {
	a := newFakeAgy(nil, "stuck")
	ok, f := agyDriver(a).AgyClearAll(1)
	if f != nil || !ok {
		t.Fatalf("clear: ok=%v f=%v", ok, f)
	}
	if a.Composer() != "" {
		t.Fatal("composer")
	}
	if got := a.Log(); len(got) != 1 || got[0] != "ctrl+u" {
		t.Fatalf("log = %v", got)
	}
}

func TestAgyRealAttachmentMenuAndComposer(t *testing.T) {
	t.Skip("真機：tmux＋agy 1.5.23 並登入（Rust 同名測試為 #[ignore]）")
}

func TestAgyRealAttachmentDrive(t *testing.T) {
	t.Skip("真機：tmux＋agy 1.5.23 並登入（Rust 同名測試為 #[ignore]）")
}

func TestAgyRealRewindEndToEnd(t *testing.T) {
	t.Skip("真機：tmux＋agy 1.5.23 並登入（Rust 同名測試為 #[ignore]）")
}

func TestAgyComposerFramedByACtxPercentDividerReadsBack(t *testing.T) {
	c := AgyComposerOf("──────────── ctx 42% ────────\n> row 1\n  row 2\n────────────────────\n")
	if c == nil || c.Windowed || c.Text != "row 1\nrow 2" {
		t.Fatalf("composer = %+v", c)
	}
}
