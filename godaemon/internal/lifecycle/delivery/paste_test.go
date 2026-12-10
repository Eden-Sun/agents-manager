package delivery

import (
	"strings"
	"testing"
)

func truncatedAt(kind, screen, sent string, rows *uint32) bool {
	l := FindLostHead(kind, screen, sent, 400)
	return l != nil && l.Truncated(rows)
}

func pasteScreen(rows ...string) string {
	return "⏺ 好\n\n─────\n❯ " + strings.Join(rows, "\n  ") + "\n─────\n"
}

func realPaste(t *testing.T, name string) (string, string) {
	return rustFixture(t, "claude-2.1.280-paste-"+name+".ansi"), rustFixture(t, "claude-2.1.280-paste-"+name+".sent")
}

func agyPaste(t *testing.T, name string) (string, string) {
	return rustFixture(t, "agy-"+name+".screen.txt"), rustFixture(t, "agy-"+name+".sent.txt")
}

func agyTruncated(screen, sent string) bool { return truncatedAt("agy", screen, sent, nil) }

func TestOnlyAVisibleLostHeadCountsAsTruncated(t *testing.T) {
	sent := "我了一堆給你才給我兩張\n20260813120139980\n20260813130350458"
	rows := u32(40)
	eq(t, truncatedAt("claude", pasteScreen("0139980", "20260813130350458"), sent, rows), true, "head gone, box not full")
	eq(t, truncatedAt("claude", pasteScreen("我了一堆給你才給我兩張", "20260813120139980", "20260813130350458"), sent, rows), false, "all there")
	eq(t, truncatedAt("claude", pasteScreen("[Pasted text #1 +2 lines]"), sent, rows), false, "folded")
	eq(t, truncatedAt("claude", pasteScreen("ab"), "ab", rows), false, "too short")
	eq(t, truncatedAt("codex", pasteScreen("0139980"), sent, rows), false, "claude only")
	eq(t, truncatedAt("claude", "⏺ 好\n", sent, rows), false, "no box")
	eq(t, truncatedAt("claude", pasteScreen("別的東西別的東西", "20260813130350458"), sent, rows), true, "not our tail")
}

func TestTheBoxHeightLimitMatchesRealClaude(t *testing.T) {
	for _, c := range [][2]uint32{{20, 5}, {24, 7}, {26, 8}, {30, 10}, {40, 15}, {50, 20}, {55, 22}} {
		eq(t, ClaudeBoxMaxRows(c[0]), int(c[1]), "rows")
	}
}

func TestABoxThatIsNotFullAndLostItsHeadIsTruncated(t *testing.T) {
	screen, sent := realPaste(t, "rows55-lost-head")
	eq(t, truncatedAt("claude", screen, sent, u32(55)), true, "rows55")
	screen, sent = realPaste(t, "rows26-box8-46lines")
	eq(t, truncatedAt("claude", screen, sent, u32(55)), true, "box8 on 55 rows")
}

func TestAFullBoxThatIsNotOurTailIsTruncated(t *testing.T) {
	screen, sent := realPaste(t, "rows26-box8-46lines")
	other := strings.Join(rustLines(sent)[:40], "\n")
	eq(t, truncatedAt("claude", screen, other, u32(26)), true, "not our tail")
}

func TestAWindowedAgyMessageThatShowsAllItsLinesIsNotTruncated(t *testing.T) {
	for _, name := range []string{"mid", "wrap40", "u6000"} {
		screen, sent := agyPaste(t, name)
		eq(t, agyTruncated(screen, sent), false, name)
	}
}

func TestAnAgyMessageWhoseFirstLineIsOnScreenIsNotJudged(t *testing.T) {
	for _, name := range []string{"u2000", "wrap10", "slash"} {
		screen, sent := agyPaste(t, name)
		eq(t, FindLostHead("agy", screen, sent, 400) == nil, true, name)
	}
}

func TestAFoldedAgyPasteIsNotJudged(t *testing.T) {
	for _, name := range []string{"l40ph", "l120seg"} {
		screen, sent := agyPaste(t, name)
		eq(t, FindLostHead("agy", screen, sent, 400) == nil, true, name)
	}
}

func TestAnAgyWindowThatShowsFewerLinesThanWereSentIsTruncated(t *testing.T) {
	screen, sent := agyPaste(t, "mid")
	eq(t, agyTruncated(screen, sent+"\n"+sent), true, "60 lines sent, 30 shown")
}

func TestAnAgyBoxWithoutTheHeadOrAMarkerIsTruncated(t *testing.T) {
	screen, sent := agyPaste(t, "wrap10")
	eq(t, agyTruncated(strings.Replace(screen, "> W01-", "> ", 1), sent), true, "head gone, no marker")
}

func TestAgyTextThatIsNotOursIsTruncatedAndNotOurs(t *testing.T) {
	_, sent := agyPaste(t, "wrap10")
	screen := "────────────────────\n> 別人打的字\n────────────────────\n"
	eq(t, agyTruncated(screen, sent), true, "truncated")
	eq(t, AgyComposerIsOurs(screen, sent), false, "not ours")
	screen, sent = agyPaste(t, "wrap10")
	eq(t, AgyComposerIsOurs(screen, sent), true, "whole message")
	screen, sent = agyPaste(t, "mid")
	eq(t, AgyComposerIsOurs(screen, sent), true, "our tail")
}

func TestASingleHiddenLineIsAWindowNotALostHead(t *testing.T) {
	screen, sent := agyPaste(t, "m26")
	eq(t, agyTruncated(screen, sent), false, "one hidden line")
	eq(t, agyTruncated(strings.Replace(screen, "more lines", "more line", 1), sent), false, "singular marker")
}

func TestAMessageThatContainsARuleLineIsNotJudged(t *testing.T) {
	screen, sent := agyPaste(t, "wrap10")
	lost := strings.Replace(screen, "> W01-", "> ", 1)
	eq(t, FindLostHead("agy", lost, sent+"\n"+strings.Repeat("─", 12), 400) == nil, true, "rule in the message")
	eq(t, FindLostHead("agy", lost, sent, 400) != nil, true, "same message without a rule")
}

func TestAnImagePlaceholderInTheBoxIsNotJudged(t *testing.T) {
	screen, sent := agyPaste(t, "wrap10")
	eq(t, FindLostHead("agy", strings.Replace(screen, "> W01-", "> [Image #1] ", 1), sent, 400) == nil, true, "image placeholder")
}

func TestAFullBoxShowingTheTailIsNotALostHead(t *testing.T) {
	for _, c := range []struct {
		name string
		rows uint32
	}{{"rows26-box8-46lines", 26}, {"rows50-box20-46lines", 50}, {"rows26-box8-7k", 26}, {"rows26-box8-wrapped", 26}} {
		screen, sent := realPaste(t, c.name)
		eq(t, FindLostHead("claude", screen, sent, 400) != nil, true, c.name+": head really off screen")
		eq(t, truncatedAt("claude", screen, sent, u32(c.rows)), false, c.name+": full box tail is whole")
		eq(t, truncatedAt("claude", screen, sent, nil), true, c.name+": unknown rows cannot prove a full box")
	}
}

func TestAPastedRowStartingWithThePromptMarkIsNotTheBoxTop(t *testing.T) {
	screen := rustFixture(t, "claude-2.1.281-paste-child-blocked-notice.ansi")
	sent := rustFixture(t, "claude-2.1.281-paste-child-blocked-notice.sent")
	n := 0
	for _, l := range rustLines(sent) {
		if strings.HasPrefix(l, "❯ ") {
			n++
		}
	}
	eq(t, n >= 2, true, "fixture quotes prompt rows")
	eq(t, FindLostHead("claude", screen, sent, 400) == nil, true, "head at the box top")
	eq(t, truncatedAt("claude", screen, sent, u32(55)), false, "not truncated")
}

func TestAHeadShorterThanTheMinimumIsNeverJudged(t *testing.T) {
	eq(t, truncatedAt("claude", pasteScreen("xyz"), "abc", u32(40)), false, "claude")
	eq(t, agyTruncated("────────────────────\n> xyz\n────────────────────\n", "abc"), false, "agy")
	eq(t, truncatedAt("claude", pasteScreen("wxyz"), "abcd", u32(40)), true, "four is enough")
}
