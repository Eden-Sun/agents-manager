//! 長段貼上（#382）：herdr 0.9.1 的 `pane.send_text` 一次超過約 1024 位元組時，**最前面的 1024 位元組會不見**，
//! 只有後面的進到 claude 的框裡（2026-09-21 實測：1048 B 只剩最後 4 行、1804 B 只剩最後 46 行）。
//! 第一層在 `HerdrClient::pane_send_text` 把它拆成小段送；這裡是第二層——按 Enter 之前再看一次框，
//! 開頭對不上就不送，不能讓 agent 收到半段。
//!
//! 但「看不到開頭」不等於缺頭（#403）：claude 不一定把分段貼上摺起來，框長到上限就只畫最後幾列。
//! 所以缺開頭時還要看框滿了沒有——滿框而且看得到的是尾段＝只是框太矮，照常按 Enter。

use super::poller::{is_rule_row, undecorate_row};
use crate::composer_parse::strip_ansi;

/// 開頭拿來比對的字數與下限：跟 `poller::composer_holds_prompt` 同一套。
const HEAD: usize = 12;
const HEAD_MIN: usize = 4;

/// claude 2.1.280 的輸入框最多畫幾列：終端列數的一半減 5（#403，2026-09-23 真 claude 實測
/// 20/24/26/30/40/50/55 列 → 5/7/8/10/15/20/22 列）。超過就捲動，只畫最後幾列、游標在尾端，上緣沒有任何捲動記號。
pub fn claude_box_max_rows(viewport_rows: usize) -> usize {
    (viewport_rows / 2).saturating_sub(5)
}

/// 框裡缺了開頭時的樣子。claude：框有幾列、框裡的字是不是送出文字的**連續尾段**；agy：框是不是 `↑ N more lines` 捲動的、
/// 看得到與隱藏的邏輯列數加起來有沒有送出的行數那麼多。
pub enum LostHead {
    Claude { rows: usize, tail_of_sent: bool },
    Agy { windowed: bool, lines: usize, expected: usize },
}

impl LostHead {
    /// 缺開頭算不算 #382：框被高度截斷（滿框）而且看得到的是尾段，只是框太矮——交給 Enter 之後的 transcript 證據；
    /// 框沒滿卻缺開頭才是 #382。畫面列數讀不到（`None`）就不能斷定框滿了，照 #382 處理：清框、之後重試，
    /// 寧可晚一輪也不送出半段。
    /// agy 的框沒有捲動標記、又看不到開頭，就是截斷；有標記時只有列數明顯不夠才算（標記之下的列是完整的，折行會讓列數只多不少）。
    pub fn truncated(&self, viewport_rows: Option<usize>) -> bool {
        match *self {
            LostHead::Claude { rows, tail_of_sent } => {
                let clipped = viewport_rows.is_some_and(|v| rows >= claude_box_max_rows(v));
                !(tail_of_sent && clipped)
            }
            LostHead::Agy { windowed, lines, expected } => !windowed || lines < expected,
        }
    }
}

fn squash(s: &str) -> String {
    s.chars().filter(|c| !c.is_whitespace()).collect()
}

/// agy 框裡看得到的字是不是送出文字的一段（整段都在、或是捲動後的尾段）。框裡是別人打的字就不是，不能清。
pub fn agy_composer_is_ours(screen: &str, sent: &str) -> bool {
    let Some(c) = crate::rewind::agy::composer(&strip_ansi(screen)) else { return false };
    let text = squash(&c.text);
    !text.is_empty() && squash(sent).contains(&text)
}

fn agy_lost_head(screen: &str, sent: &str) -> Option<LostHead> {
    let c = crate::rewind::agy::composer(&strip_ansi(screen))?;
    if c.text.contains("[Pasted text") || c.text.contains("[Image") {
        return None;
    }
    if sent.lines().any(|l| l.chars().filter(|ch| *ch == '─').count() >= 8) {
        return None;
    }
    let expected = sent.trim().lines().count();
    let (in_box, needle) = (squash(&c.text), squash(sent).chars().take(HEAD).collect::<String>());
    if needle.chars().count() < HEAD_MIN || in_box.contains(&needle) {
        return None;
    }
    Some(LostHead::Agy { windowed: c.windowed, lines: c.lines, expected })
}

/// 貼完、按 Enter 之前：claude 的框裡**看不到送出文字的開頭**時回 `Some`，由 [`LostHead::truncated`] 配上終端列數下結論。
/// 看不出來（框裡有摺起來的 `[Pasted text …]`、找不到框、字太短）一律 `None`——那些情形交給 transcript 證據。
///
/// 框從最下面那個 `❯` 讀到下緣分隔線，**空白列也算**（部署交辦那種 prompt 有空行，`poller::composer_text` 碰到空行就停）；
/// 往上找 `tail` 列——剛貼的字讓框多高就找多高，不靠「`❯` 落在 24 列外就當空框」的巧合（#403）。
pub fn lost_head(kind: &str, screen: &str, sent: &str, tail: usize) -> Option<LostHead> {
    if kind == "agy" {
        return agy_lost_head(screen, sent);
    }
    if kind != "claude" {
        return None;
    }
    let rows = box_rows(kind, screen, tail)?;
    let box_text = rows.join("\n");
    if box_text.contains("[Pasted text") {
        return None;
    }
    let (in_box, sent) = (squash(&box_text), squash(sent));
    let needle: String = sent.chars().take(HEAD).collect();
    if needle.chars().count() < HEAD_MIN || in_box.contains(&needle) {
        return None;
    }
    Some(LostHead::Claude { rows: rows.len(), tail_of_sent: !in_box.is_empty() && sent.ends_with(&in_box) })
}

/// 框裡每一列（去掉 `❯` 與縮排），從 `❯` 那列到下緣分隔線，尾端的空白列不算。
///
/// 框頂的 `❯` 畫在第 0 欄；貼進去的每一列（含換列）claude 都縮兩格。所以只認頂格的 `❯`——
/// 貼的內容自己就有 `❯ ` 開頭的列（#562：child-blocked 通知夾著子 agent 的畫面原文）時，
/// 不能把那一列當成框頂，否則整段明明都在框裡，卻判成「看不到開頭」而清框重試到天荒地老。
fn box_rows(kind: &str, screen: &str, tail: usize) -> Option<Vec<String>> {
    let plain = super::delivery::plain_without_hints(kind, screen);
    let marker = super::screen::prompt_echo_prefix(kind)?.trim_end();
    let lines: Vec<&str> = plain.lines().collect();
    let from = lines.len().saturating_sub(tail);
    let idx = from + lines[from..].iter().rposition(|l| l.starts_with(marker))?;
    let mut rows: Vec<String> = Vec::new();
    for (n, line) in lines[idx..].iter().enumerate() {
        let row = undecorate_row(line);
        if n > 0 && is_rule_row(&row) {
            break;
        }
        rows.push(if n == 0 { row[marker.len()..].trim().to_string() } else { row });
    }
    while rows.last().is_some_and(|r| r.is_empty()) {
        rows.pop();
    }
    (!rows.is_empty()).then_some(rows)
}

#[cfg(test)]
mod tests {
    use super::super::*;
    use super::{agy_composer_is_ours, claude_box_max_rows, lost_head};
    /// 判斷本身（`type_text` 那兩步合起來）：`rows` 是 `pane.get` 回的畫面列數。
    fn truncated(kind: &str, screen: &str, sent: &str, rows: Option<usize>) -> bool {
        lost_head(kind, screen, sent, 400).is_some_and(|l| l.truncated(rows))
    }
    #[test]
    fn only_a_visible_lost_head_counts_as_truncated() {
        let sent = "我了一堆給你才給我兩張\n20260813120139980\n20260813130350458";
        let screen = |rows: &[&str]| format!("⏺ 好\n\n─────\n❯\u{a0}{}\n─────\n", rows.join("\n  "));
        assert!(truncated("claude", &screen(&["0139980", "20260813130350458"]), sent, Some(40)), "開頭不見、框沒滿");
        assert!(!truncated("claude", &screen(&["我了一堆給你才給我兩張", "20260813120139980", "20260813130350458"]), sent, Some(40)), "整段都在");
        assert!(!truncated("claude", &screen(&["[Pasted text #1 +2 lines]"]), sent, Some(40)), "摺起來看不到字");
        assert!(!truncated("claude", &screen(&["ab"]), "ab", Some(40)), "太短不判");
        assert!(!truncated("codex", &screen(&["0139980"]), sent, Some(40)), "只管 claude");
        assert!(!truncated("claude", "⏺ 好\n", sent, Some(40)), "找不到框");
        assert!(truncated("claude", &screen(&["別的東西別的東西", "20260813130350458"]), sent, Some(40)), "不是尾段：看得到的字跟送出的對不上");
    }
    /// 真 claude 2.1.280 的框高上限（#403，2026-09-23 獨立 herdr session 實測）。
    #[test]
    fn the_box_height_limit_matches_real_claude() {
        for (rows, max) in [(20, 5), (24, 7), (26, 8), (30, 10), (40, 15), (50, 20), (55, 22)] {
            assert_eq!(claude_box_max_rows(rows), max, "{rows} 列");
        }
    }
    /// 真畫面（`format: ansi`、`recent_unwrapped`，跟 `read_composer` 同一種讀法）：herdr 0.9.1 分段貼進真 claude 2.1.280，
    /// 沒摺起來、框長到上限、只剩最後幾列。這些都是**完整的**貼上，只是框太矮。
    macro_rules! real {
        ($name:literal) => {
            (
                include_str!(concat!("fixtures/claude-2.1.280-paste-", $name, ".ansi")),
                include_str!(concat!("fixtures/claude-2.1.280-paste-", $name, ".sent")),
            )
        };
    }
    /// 真的 #382：一次 `pane.send_text` 1097 B，herdr 丟掉前 1024 B，框只剩 6 列、沒滿（55 列的畫面上限是 22 列）。
    #[test]
    fn a_box_that_is_not_full_and_lost_its_head_is_truncated() {
        let (screen, sent) = real!("rows55-lost-head");
        assert!(truncated("claude", screen, sent, Some(55)));
        let (screen, sent) = real!("rows26-box8-46lines");
        assert!(truncated("claude", screen, sent, Some(55)));
    }
    /// 滿框但看得到的字不是送出文字的尾段（例如使用者在框裡另外打的字）：照樣算缺頭，不按 Enter。
    #[test]
    fn a_full_box_that_is_not_our_tail_is_truncated() {
        let (screen, sent) = real!("rows26-box8-46lines");
        let other: String = sent.lines().take(40).collect::<Vec<_>>().join("\n");
        assert!(truncated("claude", screen, &other, Some(26)));
    }

    /// agy 1.5.23 實測（2026-12-03，inline 畫面，分段貼法）：整段都在框裡、框超過上限就只畫最後幾列並標 `↑ N more lines`，
    /// N 是隱藏的邏輯列數；這些都是完整的貼上。
    macro_rules! agy {
        ($name:literal) => {
            (
                include_str!(concat!("fixtures/agy-", $name, ".screen.txt")),
                include_str!(concat!("fixtures/agy-", $name, ".sent.txt")),
            )
        };
    }
    fn agy_truncated(screen: &str, sent: &str) -> bool {
        lost_head("agy", screen, sent, 400).is_some_and(|l| l.truncated(None))
    }
    #[test]
    fn a_windowed_agy_message_that_shows_all_its_lines_is_not_truncated() {
        let (screen, sent) = agy!("mid");
        assert!(!agy_truncated(screen, sent), "30 行只隱藏 5 行");
        let (screen, sent) = agy!("wrap40");
        assert!(!agy_truncated(screen, sent), "40 行、15 行隱藏");
        let (screen, sent) = agy!("u6000");
        assert!(!agy_truncated(screen, sent), "單行折成很多列，隱藏的是列");
    }
    #[test]
    fn an_agy_message_whose_first_line_is_on_screen_is_not_judged() {
        for (screen, sent) in [agy!("u2000"), agy!("wrap10"), agy!("slash")] {
            assert!(lost_head("agy", screen, sent, 400).is_none());
        }
    }
    #[test]
    fn a_folded_agy_paste_is_not_judged() {
        for (screen, sent) in [agy!("l40ph"), agy!("l120seg")] {
            assert!(lost_head("agy", screen, sent, 400).is_none(), "[Pasted text …] 佔位");
        }
    }
    #[test]
    fn an_agy_window_that_shows_fewer_lines_than_were_sent_is_truncated() {
        let (screen, sent) = agy!("mid");
        let twice = format!("{sent}\n{sent}");
        assert!(agy_truncated(screen, &twice), "送了 60 行，框裡只有 30 行");
    }
    #[test]
    fn an_agy_box_without_the_head_or_a_marker_is_truncated() {
        let (screen, sent) = agy!("wrap10");
        let lost = screen.replacen("> W01-", "> ", 1);
        assert!(agy_truncated(&lost, sent), "開頭不見、沒有 ↑ 標記");
    }
    #[test]
    fn agy_text_that_is_not_ours_is_truncated_and_not_ours() {
        let (_, sent) = agy!("wrap10");
        let screen = "────────────────────\n> 別人打的字\n────────────────────\n";
        assert!(agy_truncated(screen, sent));
        assert!(!agy_composer_is_ours(screen, sent));
        let (screen, sent) = agy!("wrap10");
        assert!(agy_composer_is_ours(screen, sent), "整段都在框裡");
        let (screen, sent) = agy!("mid");
        assert!(agy_composer_is_ours(screen, sent), "框裡是送出文字的尾段");
    }

    #[test]
    fn a_single_hidden_line_is_a_window_not_a_lost_head() {
        let (screen, sent) = agy!("m26");
        assert!(!agy_truncated(screen, sent), "26 行只隱藏 1 行");
        let singular = screen.replacen("more lines", "more line", 1);
        assert!(!agy_truncated(&singular, sent), "單數的標記也要認");
    }
    #[test]
    fn a_message_that_contains_a_rule_line_is_not_judged() {
        let (screen, sent) = agy!("wrap10");
        let lost = screen.replacen("> W01-", "> ", 1);
        let with_rule = format!("{sent}\n{}", "─".repeat(12));
        assert!(lost_head("agy", &lost, &with_rule, 400).is_none(), "送出文字有分隔線，框的上緣可能認錯");
        assert!(lost_head("agy", &lost, sent, 400).is_some(), "沒有分隔線的同一段仍判");
    }
    #[test]
    fn an_image_placeholder_in_the_box_is_not_judged() {
        let (screen, sent) = agy!("wrap10");
        let lost = screen.replacen("> W01-", "> [Image #1] ", 1);
        assert!(lost_head("agy", &lost, sent, 400).is_none(), "圖片佔位不判");
    }
}
