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
    let last = tail.first().copied().unwrap_or_default();
    if last.starts_with("Use Up/Down or 1/2, then Enter.") && tail.contains(&"Do you trust this workspace?") {
        return Some(Blocked::Trust);
    }
    if last.starts_with("↓↑ to select") && last.ends_with("Esc to quit") && tail.iter().any(|l| l.starts_with("Log in with browser")) {
        return Some(Blocked::Login);
    }
    let (top, bottom) = frame(&lines)?;
    if lines[bottom + 1..].iter().any(|l| l.contains("esc go back") || l.contains("esc close")) {
        return Some(Blocked::Menu);
    }
    let inside = &lines[top + 1..bottom];
    if inside.iter().any(|l| l.starts_with("⟩ ")) {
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

/// 空輸入框輪換的佔位提示（1.4.28 binary 裡 tips 表的全部 23 句）。純文字讀看不到灰字，只能認字串，換版就可能漏；
/// 帶樣式的讀法不靠這張表，判回合結束的路徑（poller 的閒置網）在純文字判不出時會改讀帶樣式的畫面。
const PLACEHOLDERS: [&str; 23] = [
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
];

fn is_placeholder(text: &str) -> bool {
    let t = text.trim();
    PLACEHOLDERS.iter().any(|p| t.starts_with(p))
}

/// 輸入框的狀態。任何 [`Blocked`] 畫面、或找不到 `❯` 列都是 `Unready`。純文字讀只認得 [`PLACEHOLDERS`] 裡的佔位字，
/// 其餘灰字（指令的參數提示）會算成草稿。
pub fn box_state(screen: &str) -> BoxState {
    if blocked(screen).is_some() {
        return BoxState::Unready;
    }
    let raw: Vec<&str> = screen.lines().collect();
    let lines = plain_lines(screen);
    let Some((top, bottom)) = frame(&lines) else { return BoxState::Unready };
    if !lines.get(top + 1).is_some_and(|l| l.starts_with('❯')) {
        let inside = &lines[top + 1..bottom];
        let all_indented = inside.iter().all(|l| l.trim().is_empty() || l.starts_with("  "));
        let any_content = inside.iter().any(|l| !l.trim().is_empty());
        return if all_indented && any_content { BoxState::NonEmpty } else { BoxState::Unready };
    }
    if top + 1 >= bottom {
        return BoxState::Unready;
    }
    let cells = styled_cells(raw[top + 1]);
    let marker = cells.first().copied();
    let typed = !is_placeholder(lines[top + 1].trim_start_matches('❯'))
        && cells[1..].iter().any(|c| !c.ch.is_whitespace() && !is_hint_cell(c, marker.as_ref()));
    let more = lines[top + 2..bottom].iter().any(|l| !l.trim().is_empty());
    if typed || more {
        BoxState::NonEmpty
    } else {
        BoxState::Empty
    }
}

/// 草稿首列不在畫面內時（框內所有非空列都是兩格縮排），畫面裡看得到的列是不是 `sent` 的尾段。
/// 回 `None` 表示不適用（首列在畫面內、或不是這種草稿形狀）；`Some(true)` 才是對得上。
pub fn visible_tail_matches(screen: &str, sent: &str) -> Option<bool> {
    if blocked(screen).is_some() {
        return None;
    }
    let lines = plain_lines(screen);
    let (top, bottom) = frame(&lines)?;
    if lines.get(top + 1).is_some_and(|l| l.starts_with('❯')) {
        return None;
    }
    let inside = &lines[top + 1..bottom];
    if !inside.iter().all(|l| l.trim().is_empty() || l.starts_with("  ")) {
        return None;
    }
    let rows: Vec<&str> = inside.iter().map(|l| l.trim()).filter(|l| !l.is_empty()).collect();
    if rows.is_empty() {
        return None;
    }
    let strip = |s: &str| -> String {
        s.chars().filter(|c| !c.is_whitespace() && *c != '\u{fe0e}' && *c != '\u{fe0f}').collect()
    };
    let want = strip(&rows.concat());
    if want.chars().count() < 4 {
        return Some(false);
    }
    Some(strip(sent).ends_with(&want))
}

pub fn first_line_in_view(screen: &str) -> bool {
    let lines = plain_lines(screen);
    match frame(&lines) {
        Some((top, _)) => lines.get(top + 1).is_some_and(|l| l.starts_with('❯')),
        None => false,
    }
}

/// 輸入框是空的 `❯`、而且沒有攔路畫面。回合進行中也成立（活動列在框外），要搭配 [`still_busy`] 用。
pub fn awaits_input(screen: &str) -> bool {
    box_state(screen) == BoxState::Empty
}

/// 對話區裡使用者這回合的回音列（第 0 欄的 `❯ <內容>`）。輸入框那一列（空的、草稿或佔位字）在框裡，不算。
pub fn prompt_echo_row(lines: &[&str]) -> Option<usize> {
    let plain: Vec<String> = lines.iter().map(|l| strip_ansi(l).trim_end().to_string()).collect();
    let end = frame(&plain).map_or(plain.len(), |(top, _)| top);
    (0..end).rev().find(|&i| plain[i].strip_prefix("❯ ").is_some_and(|rest| !rest.trim().is_empty()))
}

/// `◆` 開頭但不是回覆文字的列：活動列、工具紀錄（`· ctrl+o` 結尾、`— failed`＋下一列 `└`）、回合收尾與狀態通知。
fn is_event_row(row: &str, next: Option<&str>) -> bool {
    is_working_line(row)
        || row.ends_with("· ctrl+o")
        || next.is_some_and(|n| n.trim_start().starts_with('└'))
        || ["◆ Worked for ", "◆ Context compacted", "◆ Queued input", "◆ Interrupted"].iter().any(|p| row.starts_with(p))
}

/// 掛在文字段下面的工具紀錄：前後都是空列的單獨一列縮排字（`  Read a.txt`）。純文字分不出它與單行段落，只認看過的字頭。
fn is_tool_record(body: &[&str], i: usize) -> bool {
    let alone = body[i - 1].is_empty() && body.get(i + 1).is_none_or(|l| l.is_empty());
    alone && ["Read ", "Structured user input answered", "Model interrupted"].iter().any(|p| body[i].trim_start().starts_with(p))
}

/// 最後一則回音之後、框以上的最後一段回覆文字（`◆ <文字>` 與它的縮排續行）。
pub fn extract_reply(screen: &str) -> Option<String> {
    let lines = plain_lines(screen);
    let refs: Vec<&str> = lines.iter().map(String::as_str).collect();
    let end = frame(&lines).map_or(lines.len(), |(top, _)| top);
    let body = &refs[prompt_echo_row(&refs).map_or(0, |i| i + 1).min(end)..end];
    let at = (0..body.len()).rev().find(|&i| body[i].starts_with("◆ ") && !is_event_row(body[i], body.get(i + 1).copied()))?;
    let mut out = vec![body[at]["◆ ".len()..].trim().to_string()];
    for (i, line) in body.iter().enumerate().skip(at + 1) {
        match line.strip_prefix("  ") {
            Some(_) if is_tool_record(body, i) => out.push(String::new()),
            Some(rest) => out.push(rest.to_string()),
            None if line.is_empty() => out.push(String::new()),
            None => break,
        }
    }
    out.dedup_by(|a, b| a.is_empty() && b.is_empty());
    let text = out.join("\n");
    let text = text.trim();
    (!text.is_empty()).then(|| text.to_string())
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
            "◇ Compacting context (1m 5s)",
            "◇ Thinking (1h 2m 3s · esc to interrupt)",
            "◈ Thinking (5s · ctrl+c to interrupt)",
            "◇ Thinking (5s · esc to interrupt)   ",
            "◇ X — running (2m 10s)",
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
        assert_eq!(blocked(fx!("approval-tall.txt")), Some(Blocked::Approval), "幾十列指令的確認框");
        assert_eq!(blocked(fx!("approval-rule.txt")), Some(Blocked::Approval), "指令內文有一整列 ─ 的確認框");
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
            ("draft-tall", fx!("draft-tall.txt")),
            ("draft-tall-ansi", fx!("draft-tall.ansi")),
            ("draft-tall-wrap", fx!("draft-tall-wrap.txt")),
        ] {
            assert_eq!(blocked(screen), None, "{name}");
        }
    }

    #[test]
    fn quoted_trust_and_login_prompts_in_a_reply_are_not_blocking() {
        let frame = "\n────────\n❯\n────────\n  muse-ember-1.1 · low\n";
        let trust = format!("◆ It printed:\n  Do you trust this workspace?\n  Use Up/Down or 1/2, then Enter. Esc quits.\n{frame}");
        let login = format!("◆ It printed:\n  Log in with browser · Enter to choose\n  ↓↑ to select · Esc to quit\n{frame}");
        for screen in [trust, login] {
            assert_eq!(blocked(&screen), None, "{screen}");
            assert_eq!(box_state(&screen), BoxState::Empty);
            assert!(awaits_input(&screen));
        }
        assert_eq!(blocked("Do you trust this workspace?\n⟩ 1  Trust and continue\n  2  Quit\n"), None, "少了最後一列的按鍵說明");
        assert_eq!(blocked("  Log in with browser · Enter to choose\n  Set an API key\n"), None);
    }

    #[test]
    fn a_placeholder_composer_awaits_input_in_both_readings() {
        for (name, screen) in [("ansi", fx!("idle-placeholder.ansi")), ("txt", fx!("idle-placeholder.txt"))] {
            assert!(awaits_input(screen), "{name}");
            assert!(pane_awaits_input("muse", screen), "{name}");
            assert_eq!(box_state(screen), BoxState::Empty, "{name}");
            assert_eq!(composer_text("muse", screen), None, "{name}");
        }
        let frame = |row: &str| format!("◆ Hi.\n\n────────\n{row}\n────────\n  muse-ember-1.1 · low\n");
        assert!(awaits_input(&frame("❯ Start a message with ! to run a shell command yourself")));
        assert!(awaits_input(&frame("❯ Paste an image with Ctrl+V")));
        assert!(!awaits_input(&frame("❯ Type something else")));
        assert_eq!(box_state(&frame("❯ Type something else")), BoxState::NonEmpty);
        assert!(!awaits_input(fx!("draft.ansi")));
        assert!(!awaits_input(fx!("draft-multiline.ansi")));
        assert!(!awaits_input(fx!("slash-menu.ansi")));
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
        assert_eq!(box_state(fx!("draft-tall.txt")), BoxState::NonEmpty, "草稿高過可視範圍，❯ 列在畫面外");
        assert_eq!(box_state(fx!("draft-tall.ansi")), BoxState::NonEmpty, "草稿高過可視範圍，❯ 列在畫面外");
        assert_eq!(box_state(fx!("draft-tall-wrap.txt")), BoxState::NonEmpty, "中文長行折行後續行仍是兩格縮排");
        assert_eq!(box_state(fx!("slash-menu.ansi")), BoxState::NonEmpty, "框裡有 `/`");
        for (name, screen) in [
            ("trust", fx!("trust.txt")),
            ("login", fx!("login.txt")),
            ("question", fx!("question.txt")),
            ("approval", fx!("approval.txt")),
            ("approval-tall", fx!("approval-tall.txt")),
            ("approval-rule", fx!("approval-rule.txt")),
            ("model-menu", fx!("model-menu.txt")),
        ] {
            assert_eq!(box_state(screen), BoxState::Unready, "{name}");
        }
    }

    #[test]
    fn a_draft_taller_than_the_viewport_with_rule_and_choice_lines_inside_is_not_unready() {
        let rule = "─".repeat(80);
        let interior = format!("◆ Reply.\n\n{rule}\n❯ first line\n  {rule}\n  ⟩ quoted approval choice\n  more draft\n{rule}\n  muse-ember-1.1 · low\n");
        assert_eq!(blocked(&interior), None, "草稿內的 ⟩ 列不是權限確認");
        assert_eq!(box_state(&interior), BoxState::NonEmpty, "框的上緣被草稿內的分隔線誤認，第一個可見列是縮排續行");
        let approval = format!("◆ Reply.\n\n{rule}\nWould you like to run the following command?\n\n⟩ 1. Allow this stage once (y)\n{rule}\n  muse-ember-1.1 · low\n");
        assert_eq!(blocked(&approval), Some(Blocked::Approval));
        assert_eq!(box_state(&approval), BoxState::Unready);
        let mut tall = String::from("◆ Reply.\n\n────────\n❯ first line\n");
        for i in 0..60 {
            tall += &format!("  line {i}\n");
        }
        tall += "────────\n  muse-ember-1.1 · low\n";
        let want = std::iter::once("first line".to_string())
            .chain((0..60).map(|i| format!("line {i}")))
            .collect::<Vec<_>>()
            .join("\n");
        assert_eq!(composer_text("muse", &tall).as_deref(), Some(want.as_str()), "❯ 在 24 列窗口外也要讀得到草稿");
    }

    #[test]
    fn visible_tail_matches_only_when_the_visible_rows_are_the_sent_tail() {
        let sent = (1..=65).map(|i| format!("dispatch line {i:02} of the long repro paste")).collect::<Vec<_>>().join("\n");
        assert_eq!(visible_tail_matches(fx!("draft-tall.txt"), &sent), Some(true), "看得到的列是這一則的尾段");
        let other = sent.replace("dispatch line 65", "dispatch line sixty-five");
        assert_eq!(visible_tail_matches(fx!("draft-tall.txt"), &other), Some(false), "尾列對不上就不適用送出");
        assert_eq!(visible_tail_matches(fx!("draft-multiline.ansi"), &sent), None, "首列在畫面內時不適用");
        assert_eq!(visible_tail_matches(fx!("approval-tall.txt"), &sent), None, "確認框不適用");
        assert_eq!(composer_text("muse", fx!("draft-tall.txt")), None, "首列不在畫面內時不把框外的 ❯ 回音當草稿");
        let phrase = "這是一行很長的中文文字用來測試折行之後是否仍然縮排兩格繼續延伸到下一列去";
        let mut wrap_sent = String::new();
        for i in 1..14 {
            wrap_sent += &format!("dispatch line {i:02} of the long repro paste\n");
        }
        wrap_sent += &"=".repeat(220);
        wrap_sent.push('\n');
        for _ in 0..16 {
            wrap_sent += phrase;
            wrap_sent += phrase;
            wrap_sent.push('\n');
        }
        wrap_sent += "中間有 tab\t在這裡\t之後還有字 tail-tab-check-line\n警告 ⚠️ 這一行含變體符號 tail-warning-check-line\n";
        for i in 33..66 {
            wrap_sent += &format!("dispatch line {i:02} of the long repro paste\n");
        }
        for screen in [fx!("draft-tall-wrap.txt"), fx!("draft-tall-wrap.ansi")] {
            assert_eq!(blocked(screen), None);
            assert_eq!(box_state(screen), BoxState::NonEmpty);
            assert_eq!(composer_text("muse", screen), None);
            assert_eq!(visible_tail_matches(screen, wrap_sent.trim_end()), Some(true), "tab 被畫成空格、折行續行都對得上尾段");
            assert_eq!(visible_tail_matches(screen, "unrelated submission"), Some(false));
        }
        let rule = "─".repeat(80);
        let scr = format!("{rule}\n  first visible row has   spaces here and ⚠ symbol\n  tail row ends here\n{rule}\n  muse-ember-1.1 · low\n");
        assert_eq!(visible_tail_matches(&scr, "earlier rows\nfirst visible row has\tspaces here and ⚠️ symbol\ntail row ends here"), Some(true), "tab 與變體符號不擋尾段核對");
        let run = "=".repeat(220);
        let scr2 = format!("{rule}\n  {}\n  {}\n  tail row\n{rule}\n  muse-ember-1.1 · low\n", "=".repeat(113), "=".repeat(107));
        assert_eq!(visible_tail_matches(&scr2, &format!("before\n{run}\ntail row")), Some(true), "長串 ==== 的折行碎片也對得上");
    }

    #[test]
    fn the_shared_composer_entry_points_understand_muse() {
        use crate::composer_parse::box_state as shared;
        assert_eq!(shared("muse", fx!("idle-placeholder.ansi")), BoxState::Empty);
        assert_eq!(shared("muse", fx!("draft.ansi")), BoxState::NonEmpty);
        assert_eq!(shared("muse", fx!("draft-tall.txt")), BoxState::NonEmpty);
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

    #[test]
    fn every_rotating_tip_reads_as_an_empty_composer_in_plain_text() {
        let frame = |row: &str| format!("◆ Hi.\n\n────────\n{row}\n────────\n  muse-ember-1.1 · low\n");
        for tip in PLACEHOLDERS {
            assert!(awaits_input(&frame(&format!("❯ {tip}"))), "{tip}");
        }
        assert!(awaits_input(&frame("❯ Paste an image with Ctrl+V — file paths and URLs work too")));
        assert!(awaits_input(&frame("❯ Ask to monitor a running build or log and get pinged on changes")), "2026-12-11 實機 w17:p1EC");
    }

    #[test]
    fn an_unknown_tip_is_empty_in_the_styled_reading_only() {
        let row = "\u{1b}[0m\u{1b}[38;2;90;160;255m❯ \u{1b}[0m\u{1b}[38;2;103;108;116mA tip a later version adds\u{1b}[0m";
        let styled = format!("◆ Hi.\n\n────────\n{row}\n────────\n  muse-ember-1.1 · low\n");
        assert!(awaits_input(&styled));
        assert!(!awaits_input(&strip_ansi(&styled)), "純文字讀不到灰字，只能當草稿");
    }

    #[test]
    fn the_composer_row_is_never_the_prompt_echo() {
        let screen = "❯ do the thing\n\n◆ Done it.\n  Second line.\n\n◆ Worked for 15m 49s · 10:39 PM · 11/Dec\n\n────────\n❯ Ask to monitor a running build or log and get pinged on changes\n────────\n  muse-ember-1.1 · high\n";
        let lines: Vec<&str> = screen.lines().collect();
        assert_eq!(prompt_echo_row(&lines), Some(0));
        assert_eq!(extract_reply(screen).as_deref(), Some("Done it.\nSecond line."));
        assert_eq!(prompt_echo_row(&["────────", "❯ Paste an image with Ctrl+V", "────────", "  muse-ember-1.1"]), None);
    }

    #[test]
    fn the_reply_is_the_last_text_block_not_a_tool_or_closing_row() {
        assert_eq!(extract_reply(fx!("worked.txt")).as_deref(), Some("Green and apple."));
        assert_eq!(extract_reply(fx!("tool-running.txt")), None, "回音之後還沒有文字");
        let failed = "❯ go\n\n◆ Starting.\n\n◆ Ran (x) & echo y — failed\n  └ unmanaged shell backgrounding is not allowed\n\n◆ Ran 2 commands · a · b ✗ · 3.1s · ctrl+o\n\n◆ Edited a.rs (+1 −1) · ctrl+o\n\n◆ Thinking (5s · esc to interrupt)\n\n────────\n❯\n────────\n  muse-ember-1.1\n";
        assert_eq!(extract_reply(failed).as_deref(), Some("Starting."));
        let paragraphs = "❯ go\n\n◆ First.\n\n  Second paragraph.\n\n◆ Worked for 2s · 1:00 PM · 11/Dec\n\n────────\n❯\n────────\n  muse-ember-1.1\n";
        assert_eq!(extract_reply(paragraphs).as_deref(), Some("First.\n\nSecond paragraph."));
        let record = "❯ go\n\n◆ Reading a.txt now.\n\n  Read a.txt\n\n◇ Thinking (2s · esc to interrupt)\n\n────────\n❯\n────────\n  muse-ember-1.1\n";
        assert_eq!(extract_reply(record).as_deref(), Some("Reading a.txt now."), "掛在文字段下的工具紀錄不是回覆");
        assert_eq!(extract_reply("❯ go\n\n◆ Interrupted · Report issues with /feedback\n\n────────\n❯\n────────\n  m\n"), None);
    }
}
