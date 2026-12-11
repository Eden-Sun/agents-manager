//! Muse Code 的終端畫面判讀（1.4.28 實錄，fixtures `muse-1.4.28-*`；規則出處 `reports/muse-tui-probe.md`）。
//!
//! 畫面底部固定是「整列 `─`／輸入框或確認框／整列 `─`／狀態列或選單」。活動列與提問面板畫在上緣規則線之上，
//! `/model` 之類的選單畫在下緣規則線之下，權限確認則取代輸入框本身。

use crate::composer_parse::{luma, strip_ansi, styled_cells, BoxState, Cell};

/// 需要人按鍵才會往下走的畫面。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Blocked {
    /// `Do you trust this workspace?`
    Trust,
    /// 未登入的啟動選單。
    Login,
    /// `request_user_input` 的提問面板（含送出前的確認頁）。
    Question,
    /// 取代輸入框的權限確認。
    Approval,
    /// 輸入框下方的選單（`/model`、`/effort`、`/hud`）：開著時打的字會變成過濾字。
    Menu,
}

const FRAME_TAIL: usize = 24;
const ZONE_ROWS: usize = 60;

fn is_rule(s: &str) -> bool {
    let t = s.trim();
    t.chars().count() >= 3 && t.chars().all(|c| c == '─')
}

fn plain_lines(screen: &str) -> Vec<String> {
    screen.lines().map(|l| strip_ansi(l).trim_end().to_string()).collect()
}

/// 底部框的上下兩條規則線。
fn frame(lines: &[String]) -> Option<(usize, usize)> {
    let from = lines.len().saturating_sub(FRAME_TAIL);
    let bottom = (from..lines.len()).rev().find(|&i| is_rule(&lines[i]))?;
    let top = (0..bottom).rev().find(|&i| is_rule(&lines[i]))?;
    Some((top, bottom))
}

fn is_duration(s: &str) -> bool {
    let mut parts = s.split_whitespace().peekable();
    parts.peek().is_some() && parts.all(super::is_elapsed_token)
}

/// 進行中的活動列：`◇ Thinking (5s · esc to interrupt)`、`◈ Running command · … — running (8s · esc to interrupt)`、
/// `◇ Request user input Color — running (10s)`、`◇ Compacting context (1s)`。字頭在 `◇◈◆` 之間輪播，`◆` 同時是回覆的
/// 字頭，所以認括號裡的經過時間；完成列（`◆ Worked for 1m 01s · …`、`◆ Ran command · … · 16s · ctrl+o`）沒有括號。
pub fn is_working_line(line: &str) -> bool {
    let Some(rest) = line.strip_prefix(['◇', '◈', '◆']) else { return false };
    let rest = rest.trim();
    let Some(body) = rest.strip_suffix(')') else { return false };
    let Some((head, inner)) = body.rsplit_once(" (") else { return false };
    let mut parts = inner.split(" · ");
    if !parts.next().is_some_and(is_duration) {
        return false;
    }
    match parts.next() {
        Some(hint) => hint.ends_with(" to interrupt") && parts.next().is_none(),
        None => head.ends_with("— running") || head == "Compacting context",
    }
}

/// 緊鄰框上方、由下往上第一列「頂格」的內容列。縮排列（提問面板、回覆續行）、`└` 提示列與佇列區塊都跳過。
fn status_row(lines: &[String], top: usize) -> Option<&str> {
    lines[top.saturating_sub(ZONE_ROWS)..top]
        .iter()
        .rev()
        .map(String::as_str)
        .find(|l| !l.is_empty() && !l.starts_with(' ') && !l.starts_with('└') && !l.starts_with("◆ Queued input"))
}

/// 回合還在跑（含回覆後的 `Double checking`、等使用者回答、context 壓縮）。
pub fn still_busy(screen: &str) -> bool {
    let lines = plain_lines(screen);
    let top = frame(&lines).map_or(lines.len(), |(top, _)| top);
    status_row(&lines, top).is_some_and(is_working_line)
}

pub fn blocked(screen: &str) -> Option<Blocked> {
    let lines = plain_lines(screen);
    let tail: Vec<&str> = lines.iter().rev().map(|l| l.trim()).filter(|l| !l.is_empty()).take(14).collect();
    if tail.contains(&"Do you trust this workspace?") && tail.iter().any(|l| l.starts_with("Use Up/Down or 1/2, then Enter.")) {
        return Some(Blocked::Trust);
    }
    if tail.iter().any(|l| l.starts_with("Log in with browser")) && tail.iter().any(|l| l.ends_with("Esc to quit")) {
        return Some(Blocked::Login);
    }
    let (top, bottom) = frame(&lines)?;
    if lines[bottom + 1..].iter().any(|l| l.contains("esc go back") || l.contains("esc close")) {
        return Some(Blocked::Menu);
    }
    let inside = &lines[top + 1..bottom];
    if !inside.first().is_some_and(|l| l.starts_with('❯')) && inside.iter().any(|l| l.trim_start().starts_with('⟩')) {
        return Some(Blocked::Approval);
    }
    let panel = lines[top.saturating_sub(ZONE_ROWS)..top].iter().rev().take_while(|l| l.is_empty() || l.starts_with(' '));
    let question = panel
        .map(|l| l.trim())
        .any(|l| l.starts_with("Enter to select · ↑/↓ to move") || l.starts_with("Review answers before submit ·"));
    question.then_some(Blocked::Question)
}

/// 空的輸入框佔位字（`Type @ to search …`，會輪換）與指令的參數提示（`/resume [--last|<id-or-name>]`）是比字頭暗的灰字；
/// 使用者打的字比字頭亮，斜線指令與字頭同色。
pub fn is_hint_cell(cell: &Cell, marker: Option<&Cell>) -> bool {
    if cell.dim {
        return true;
    }
    match (cell.fg_rgb, marker.and_then(|m| m.fg_rgb)) {
        (Some(fg), Some(marker_fg)) => luma(fg) < 0.85 * luma(marker_fg),
        _ => false,
    }
}

/// 輸入框的狀態。任何 [`Blocked`] 畫面、或找不到 `❯` 列都是 `Unready`。純文字讀分不出佔位字，會回 `NonEmpty`：
/// 要判空請用帶樣式的讀法。
pub fn box_state(screen: &str) -> BoxState {
    if blocked(screen).is_some() {
        return BoxState::Unready;
    }
    let raw: Vec<&str> = screen.lines().collect();
    let lines = plain_lines(screen);
    let Some((top, bottom)) = frame(&lines) else { return BoxState::Unready };
    if !lines.get(top + 1).is_some_and(|l| l.starts_with('❯')) || top + 1 >= bottom {
        return BoxState::Unready;
    }
    let cells = styled_cells(raw[top + 1]);
    let marker = cells.first().copied();
    let typed = cells[1..].iter().any(|c| !c.ch.is_whitespace() && !is_hint_cell(c, marker.as_ref()));
    let more = lines[top + 2..bottom].iter().any(|l| !l.trim().is_empty());
    if typed || more {
        BoxState::NonEmpty
    } else {
        BoxState::Empty
    }
}

/// 輸入框是空的 `❯`、而且沒有攔路畫面。回合進行中也成立（活動列在框外），要搭配 [`still_busy`] 用。
pub fn awaits_input(screen: &str) -> bool {
    if blocked(screen).is_some() {
        return false;
    }
    let lines = plain_lines(screen);
    frame(&lines).is_some_and(|(top, bottom)| bottom == top + 2 && lines[top + 1] == "❯")
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::composer_parse::{composer_text, pane_awaits_input, BoxState};

    macro_rules! fx {
        ($name:literal) => {
            include_str!(concat!("../../../am-lifecycle/src/lifecycle/fixtures/muse-1.4.28-", $name))
        };
    }

    #[test]
    fn working_lines_are_told_from_finished_rows() {
        for busy in [
            "◇ Thinking (1s · esc to interrupt)",
            "◈ Calling tools (14s · esc to interrupt)",
            "◆ Double checking (1m 03s · esc to interrupt)",
            "◈ Running command · Run sleep command — running (8s · esc to interrupt)",
            "◇ Request user input Color, Fruit — running (10s)",
            "◆ Compacting context (4s)",
        ] {
            assert!(is_working_line(busy), "{busy}");
        }
        for done in [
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
        ] {
            assert!(!is_working_line(done), "{done}");
        }
    }

    #[test]
    fn busy_screens() {
        for (name, screen) in [
            ("thinking", fx!("thinking.txt")),
            ("thinking.ansi", fx!("thinking.ansi")),
            ("double-checking", fx!("double-checking.txt")),
            ("tool-running", fx!("tool-running.txt")),
            ("compacting", fx!("compacting.txt")),
            ("question", fx!("question.txt")),
            ("question-review", fx!("question-review.txt")),
            ("approval", fx!("approval.txt")),
            ("queued", fx!("queued.txt")),
        ] {
            assert!(still_busy(screen), "{name}");
        }
    }

    #[test]
    fn idle_screens() {
        for (name, screen) in [
            ("idle-start", fx!("idle-start.ansi")),
            ("idle-placeholder", fx!("idle-placeholder.ansi")),
            ("idle-placeholder.txt", fx!("idle-placeholder.txt")),
            ("compacted", fx!("compacted.txt")),
            ("worked", fx!("worked.txt")),
            ("interrupted", fx!("interrupted.txt")),
            ("draft", fx!("draft.ansi")),
            ("model-menu", fx!("model-menu.txt")),
            ("trust", fx!("trust.txt")),
        ] {
            assert!(!still_busy(screen), "{name}");
        }
    }

    #[test]
    fn blocked_screens() {
        assert_eq!(blocked(fx!("trust.txt")), Some(Blocked::Trust));
        assert_eq!(blocked(fx!("login.txt")), Some(Blocked::Login));
        assert_eq!(blocked(fx!("question.txt")), Some(Blocked::Question));
        assert_eq!(blocked(fx!("question-review.txt")), Some(Blocked::Question));
        assert_eq!(blocked(fx!("approval.txt")), Some(Blocked::Approval));
        assert_eq!(blocked(fx!("model-menu.txt")), Some(Blocked::Menu));
        assert_eq!(blocked(fx!("effort-menu.txt")), Some(Blocked::Menu));
        assert_eq!(blocked(fx!("hud-menu.txt")), Some(Blocked::Menu));
        for (name, screen) in [
            ("idle-start", fx!("idle-start.ansi")),
            ("idle-placeholder", fx!("idle-placeholder.ansi")),
            ("thinking", fx!("thinking.txt")),
            ("tool-running", fx!("tool-running.txt")),
            ("queued", fx!("queued.txt")),
            ("slash-menu", fx!("slash-menu.ansi")),
            ("worked", fx!("worked.txt")),
        ] {
            assert_eq!(blocked(screen), None, "{name}");
        }
    }

    #[test]
    fn a_quoted_panel_footer_in_the_transcript_is_not_a_question() {
        let screen = "◆ The panel says:\n  Enter to select · ↑/↓ to move · Esc to interrupt\n\n◆ Done.\n\n────────\n❯\n────────\n  muse-ember-1.1 · low\n";
        assert_eq!(blocked(screen), None);
        assert!(awaits_input(screen));
    }

    #[test]
    fn composer_states() {
        assert_eq!(box_state(fx!("idle-start.ansi")), BoxState::Empty);
        assert_eq!(box_state(fx!("idle-placeholder.ansi")), BoxState::Empty, "灰字佔位不是草稿");
        assert_eq!(box_state(fx!("thinking.ansi")), BoxState::Empty, "回合中框是空的");
        assert_eq!(box_state(fx!("draft.ansi")), BoxState::NonEmpty);
        assert_eq!(box_state(fx!("draft-multiline.ansi")), BoxState::NonEmpty);
        assert_eq!(box_state(fx!("slash-menu.ansi")), BoxState::NonEmpty, "框裡有 `/`");
        for (name, screen) in [
            ("trust", fx!("trust.txt")),
            ("login", fx!("login.txt")),
            ("question", fx!("question.txt")),
            ("approval", fx!("approval.txt")),
            ("model-menu", fx!("model-menu.txt")),
        ] {
            assert_eq!(box_state(screen), BoxState::Unready, "{name}");
        }
    }

    #[test]
    fn the_shared_composer_entry_points_understand_muse() {
        use crate::composer_parse::box_state as shared;
        assert_eq!(shared("muse", fx!("idle-placeholder.ansi")), BoxState::Empty);
        assert_eq!(shared("muse", fx!("draft.ansi")), BoxState::NonEmpty);
        assert_eq!(shared("muse", fx!("approval.txt")), BoxState::Unready);
        assert!(pane_awaits_input("muse", fx!("idle-start.ansi")));
        assert!(pane_awaits_input("muse", fx!("thinking.txt")));
        assert!(!pane_awaits_input("muse", fx!("draft.ansi")));
        for name_screen in [fx!("question.txt"), fx!("model-menu.txt"), fx!("approval.txt"), fx!("trust.txt")] {
            assert!(!pane_awaits_input("muse", name_screen));
        }
        assert_eq!(composer_text("muse", fx!("draft.ansi")).as_deref(), Some("hello muse probe"));
        assert_eq!(composer_text("muse", fx!("draft-multiline.ansi")).as_deref(), Some("second"));
        assert_eq!(composer_text("muse", fx!("slash-menu.ansi")).as_deref(), Some("/"));
        assert_eq!(composer_text("muse", fx!("idle-placeholder.ansi")), None);
        assert_eq!(composer_text("muse", fx!("approval.txt")), None, "確認框開著時，上面的回音列不是草稿");
        assert_eq!(composer_text("muse", fx!("question.txt")), None);
    }
}
