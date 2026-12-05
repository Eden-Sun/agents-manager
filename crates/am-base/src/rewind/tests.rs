//! 對話倒回的測試。
//! - 讀畫面：用 2026-09-23 實機截的 claude 2.1.280 畫面（`claude_2.1.280_rewind_*.txt`，pyte 算出來的可見畫面，同 herdr `pane.read visible`）。
//! - 狀態機：[`FakeTui`] 照實機的樣子畫選單／確認頁、照實機的規則處理按鍵，可以注入各種壞掉的情況；不碰真 herdr、真 claude。

use super::*;
use std::sync::Arc;
use crate::db;
use crate::lifecycle::{self, LcError, LcResult};
use crate::runners::rewind::{rewind, rewind_with};
use crate::state::App;
use crate::testing as tt;
use serde_json::{json, Value};
use std::sync::Mutex as StdMutex;

const IDLE: &str = include_str!("claude_2.1.280_rewind_idle.txt");
const MENU_CURRENT: &str = include_str!("claude_2.1.280_rewind_menu_current.txt");
const MENU_2337_CURRENT: &str = include_str!("claude_2.1.337_rewind_menu_current.txt");
const MENU_MULTI: &str = include_str!("claude_2.1.280_rewind_menu_selected_multiline.txt");
const MENU_LONG: &str = include_str!("claude_2.1.280_rewind_menu_selected_long_24rows.txt");
const CONFIRM_SHORT: &str = include_str!("claude_2.1.280_rewind_confirm_short_multiline.txt");
const CONFIRM_4_LINES: &str = include_str!("claude_2.1.280_rewind_confirm_truncated_4_lines_24rows.txt");
const CONFIRM_LONG: &str = include_str!("claude_2.1.280_rewind_confirm_truncated_long_24rows.txt");
const CUT_CONFIRM_40: &str = include_str!("claude_2.1.332_rewind_confirm_cut_40cols.txt");
const CUT_CONFIRM_60: &str = include_str!("claude_2.1.332_rewind_confirm_cut_60cols.txt");
const FULL_CONFIRM_80: &str = include_str!("claude_2.1.332_rewind_confirm_full_80cols.txt");
const CUT_MENU_60: &str = include_str!("claude_2.1.332_rewind_menu_cut_60cols.txt");
const WIDE_CONFIRM_210: &str = include_str!("claude_2.1.33x_rewind_confirm_wide_cut_mark.txt");
const WIDE_MENU_210: &str = include_str!("claude_2.1.33x_rewind_menu_wide_cut_mark.txt");
/// 實機（claude 2.1.33x，m4p，pane 寬約 210）：目標是三行，第二行是網址；網址網址不變，`…` 單獨成一行。
const THREE_LINE_TARGET: &str = "查\nhttps://docs.google.com/spreadsheets/d/1FAKEfakeFAKEfakeFAKEfakeFAKE0123456789abcdEFGH/edit?gid=4#gid=4\n是我要給錠嵂的，是否合理";
/// 實機（claude 2.1.332，tmux 40／60／80 欄）倒回確認頁的目標：單行、雙空白、超長網址。網址是假的。
const LONG_URL_TARGET: &str = "查  https://docs.google.com/spreadsheets/d/1FAKEfakeFAKEfakeFAKEfakeFAKE0123456789abcdEFGH/edit?gid=4#gid=4  是我要給錠嵂的，是否合理";
const REFILLED: &str = include_str!("claude_2.1.280_rewind_restored_composer_refilled.txt");
const CLEARED: &str = include_str!("claude_2.1.280_rewind_restored_composer_cleared.txt");
const CONFIRM_14_ROWS: &str = include_str!("claude_2.1.280_rewind_confirm_options_cut_off_14rows.txt");
const REFILLED_TAIL: &str = include_str!("claude_2.1.280_rewind_restored_composer_tail_14rows.txt");
/// 2.1.286 實機（2026-09-30，拋棄式安裝＋拋棄式 herdr pane，60 欄，`pane read --source visible`，#746）：先送 16 則短訊息，
/// 溢出列改成 `↑ N more`／`↓ N more`（舊版是 `↑ N more above`／`↓ N more below`），每則底下 `No code changes`。
const MENU_2286_CURRENT: &str = include_str!("claude_2.1.286_rewind_menu_current.txt");
/// 同一個選單往上 5 格：上下都有溢出列。
const MENU_2286_MIDDLE: &str = include_str!("claude_2.1.286_rewind_menu_middle.txt");
/// 在上面那一則按 Enter 的確認頁：標題改成 `Confirm you want to restore to the point before…`（少了 `the conversation`）。
const CONFIRM_2286: &str = include_str!("claude_2.1.286_rewind_confirm.txt");
/// 7178806b 的實機畫面（帶樣式）：輸入列只有 dim 的「建議下一句」`Initialize git`。
const SUGGESTION: &str = include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.280-prompt-suggestion.ansi");

const SECOND: &str = "Second prompt, line one.\nLine two mentions BANANA.\nReply with just OK.";
const THIRD: &str = "Third prompt is deliberately long so that the rewind menu has to truncate it: it talks about cherries, dates, elderberries, figs, grapes, honeydew melons, kiwis, lemons, mangoes, nectarines, oranges, papayas and quinces, and then finally asks you to reply with just OK.";

fn long_words() -> String {
    (0..220).map(|i| format!("word{i}")).collect::<Vec<_>>().join(" ") + " reply OK"
}

fn thirty_lines() -> String {
    (0..30).map(|i| format!("multi line {i} of the thirty line prompt")).collect::<Vec<_>>().join("\n") + "\nReply with just OK."
}

#[test]
fn the_real_menu_is_read_with_its_cursor() {
    let m = parse_menu(MENU_CURRENT).expect("選單");
    assert_eq!(m.selected, None, "一開始游標在 (current)");
    let m = parse_menu(MENU_MULTI).expect("選單");
    assert_eq!(m.selected.as_deref(), Some("Second prompt, line one.…"));
    assert!(entry_matches(m.selected.as_deref().unwrap(), SECOND), "多行的只顯示第一行加 …");
    let m = parse_menu(MENU_LONG).expect("選單");
    assert!(entry_matches(m.selected.as_deref().unwrap(), &long_words()), "太長的在欄寬截斷加 …");
    assert!(!entry_matches(m.selected.as_deref().unwrap(), THIRD));
}

/// 2.1.286 的溢出列是 `↑ N more`／`↓ N more`：選單照樣讀得到游標，確認頁照樣讀得到原文；2.1.280 的舊畫面（上一個測試）也還認得。
#[test]
fn the_2_1_286_menu_with_short_overflow_rows_is_read() {
    let m = parse_menu(MENU_2286_CURRENT).expect("選單");
    assert_eq!(m.selected, None, "一開始游標在 (current)");
    assert!(m.block.contains("↑ 23 more"), "{}", m.block);
    let m = parse_menu(MENU_2286_MIDDLE).expect("選單");
    assert_eq!(m.selected.as_deref(), Some("Message 12: reply with just OK."));
    assert!(entry_matches(m.selected.as_deref().unwrap(), "Message 12: reply with just OK."));
    assert!(!entry_matches(m.selected.as_deref().unwrap(), "Message 11: reply with just OK."), "溢出列上面那一則不是游標");
    assert!(m.block.contains("↑ 18 more") && m.block.contains("↓ 5 more"), "{}", m.block);
    assert_ne!(parse_menu(MENU_2286_CURRENT).unwrap().block, m.block, "游標移動看得出來");
    assert!(in_rewind_ui(MENU_2286_CURRENT) && in_rewind_ui(MENU_2286_MIDDLE) && in_rewind_ui(CONFIRM_2286));

    assert!(parse_menu(CONFIRM_2286).is_none(), "確認頁不是選單");
    let c = parse_confirm(CONFIRM_2286).expect("確認頁");
    assert_eq!(c.quoted, vec!["Message 12: reply with just OK."], "不含 (31s ago)");
    assert!(confirm_matches(&c.quoted, "Message 12: reply with just OK."));
    assert!(!confirm_matches(&c.quoted, "Message 11: reply with just OK."));
    assert!(parse_confirm(MENU_2286_MIDDLE).is_none());
}

/// 歷史裡的 `❯ <prompt>` 不是選單；確認頁也不是選單；閒著的畫面兩者都不是。
#[test]
fn history_prompts_and_the_confirm_page_are_not_the_menu() {
    assert!(parse_menu(IDLE).is_none());
    assert!(parse_menu(CONFIRM_SHORT).is_none());
    assert!(parse_confirm(MENU_MULTI).is_none());
    assert!(!in_rewind_ui(IDLE) && !in_rewind_ui(REFILLED) && !in_rewind_ui(CLEARED));
    assert!(in_rewind_ui(MENU_CURRENT) && in_rewind_ui(CONFIRM_SHORT));
    assert!(parse_menu(MENU_2337_CURRENT).is_some(), "2.1.337 的 /rewind 選單（#2302）");
}

#[test]
fn the_real_confirm_page_is_read_and_matched() {
    let c = parse_confirm(CONFIRM_SHORT).expect("確認頁");
    assert_eq!(c.quoted, vec!["Second prompt, line one.", "Line two mentions BANANA.", "Reply with just OK."], "不含 (42s ago)");
    assert!(confirm_matches(&c.quoted, SECOND));
    assert!(!confirm_matches(&c.quoted, THIRD));
    assert!(!confirm_matches(&c.quoted, "Second prompt, line one."), "畫面比目標多：不是同一則");
}

/// 確認頁截斷沒有任何記號：多行的只印前 4 行、長的一行只印約 6 個折行。前綴對上而且確實是截斷的長度才算。
#[test]
fn a_truncated_confirm_page_matches_by_prefix_only_when_it_is_long_enough() {
    let c = parse_confirm(CONFIRM_4_LINES).expect("確認頁");
    assert_eq!(c.quoted.len(), 4);
    assert!(confirm_matches(&c.quoted, &thirty_lines()));
    let c = parse_confirm(CONFIRM_LONG).expect("確認頁");
    assert!(confirm_matches(&c.quoted, &long_words()), "折行不算差異");
    let short = vec!["multi line 0 of the thirty line prompt".to_string(), "multi line 1 of the thirty line prompt".to_string()];
    assert!(!confirm_matches(&short, &thirty_lines()));
}

/// 2.1.332 窄 pane（40、60 欄）：原文在最後一行尾端截斷加 `…`，只剩 3 行。以前要求 4 行而判成 text_mismatch（#2224）。
#[test]
fn a_narrow_pane_confirm_cut_with_an_ellipsis_matches_by_prefix() {
    for (screen, cols) in [(CUT_CONFIRM_40, 40), (CUT_CONFIRM_60, 60)] {
        let c = parse_confirm(screen).expect("確認頁");
        assert_eq!(c.quoted.len(), 3, "{cols} 欄：{:?}", c.quoted);
        assert!(c.quoted.last().unwrap().ends_with('…'));
        assert!(confirm_matches(&c.quoted, LONG_URL_TARGET), "{cols} 欄的截斷頁要對得上");
    }
}

/// 寬 pane（2.1.33x 實機）：截斷記號 `…` 單獨成一行，前面的網址完整。前綴是網址，不是只有「查」。
#[test]
fn a_wide_pane_confirm_with_a_lone_ellipsis_line_matches_the_three_line_target() {
    let c = parse_confirm(WIDE_CONFIRM_210).expect("確認頁");
    assert_eq!(c.quoted.len(), 3, "{:?}", c.quoted);
    assert_eq!(c.quoted.last().map(String::as_str), Some("…"));
    assert!(confirm_matches(&c.quoted, THREE_LINE_TARGET));
    let other_url = THREE_LINE_TARGET.replace("1FAKEfakeFAKEfakeFAKEfakeFAKE", "1OTHERotherOTHERotherOTHER");
    assert!(!confirm_matches(&c.quoted, &other_url), "網址不同就不是同一則");
    assert!(!confirm_matches(&quoted("查\n…"), THREE_LINE_TARGET), "只剩一個字的前綴不算");
}

/// 寬 pane 的選單：多行的只顯示第一行，後面接 `…`（`查 …`）。第一行對上，確認頁才是那道防線。
#[test]
fn the_wide_pane_menu_entry_shows_the_first_line_and_matches() {
    let entry = WIDE_MENU_210.lines().map(str::trim).find(|l| l.starts_with("查")).expect("選單列");
    assert_eq!(entry, "查 …");
    assert!(entry_matches(entry, THREE_LINE_TARGET));
    assert!(!entry_matches(entry, "嗨\n是我要給錠嵂的"), "第一行不同");
}

/// 選項和標題都被捲掉，只剩說明句（2.1.33x 的新字樣）也認得出確認頁。
#[test]
fn the_confirm_note_alone_identifies_the_confirm_page() {
    let screen = "  Rewind\n\n  Restore to the point before you sent this message:\n\n  │ 查\n  │ …\n  │ (1m ago)\n\n  The conversation goes back to before this message.\n  The code will be unchanged.\n";
    let c = parse_confirm(screen).expect("只看得到說明句也要認得出");
    assert_eq!(c.quoted, vec!["查".to_string(), "…".to_string()]);
    assert!(!confirm_matches(&c.quoted, THREE_LINE_TARGET), "前綴只有一個字");
}

/// 80 欄沒截斷：整則照常整則對上。
#[test]
fn a_full_confirm_page_still_matches_the_whole_message() {
    let c = parse_confirm(FULL_CONFIRM_80).expect("確認頁");
    assert!(confirm_matches(&c.quoted, LONG_URL_TARGET));
}

/// 選單上的同一則（截斷到欄寬）要對得上，不然選單那步就會 not_in_menu。
#[test]
fn the_narrow_pane_menu_entry_matches_the_long_url_target() {
    let entry = CUT_MENU_60.lines().map(str::trim).find(|l| l.starts_with("查")).expect("選單列");
    assert!(entry.ends_with('…'));
    assert!(entry_matches(entry, LONG_URL_TARGET));
    assert!(parse_menu(CUT_MENU_60).is_some());
}

/// 有截斷記號也要防誤選：前綴太短，或前綴其實是別則，都不算。
#[test]
fn a_cut_mark_does_not_make_a_short_or_different_prefix_match() {
    let cut = |lines: &[&str]| lines.iter().map(|l| l.to_string()).collect::<Vec<_>>();
    assert!(!confirm_matches(&cut(&["查…"]), LONG_URL_TARGET), "前綴只有一個字");
    assert!(!confirm_matches(&cut(&["查  https://docs.g…"]), "查  https://docs.google.com/spreadsheets/d/x  別的內容"), "前綴 24 字以內");
    let other = "查詢  https://docs.google.com/spreadsheets/d/1FAKEfakeFAKEfakeFAKEfakeFAKE0123456789abcdEFGH/edit?gid=4#gid=4  是我要給錠嵂的";
    assert!(!confirm_matches(&cut(&["查  https://docs.google.com/spreadsheets/d/1FAKEf…"]), other), "首行不同");
    assert!(!confirm_matches(&cut(&["查  https://docs.google.com/spreadsheets/d/1FAKEfakeFAKEfakeFAKEfakeFAKE0123…"]), "查  https://docs.google.com/spreadsheets/d/1FAKEfakeFAKEfakeFAKEfakeFAKE9999"), "截斷前的字已經不同");
}

/// 14 列的 pane：選項整組被擠出畫面，只剩說明兩行。一樣認得出是確認頁、讀得到原文（之後按 `1` 選，不靠游標）。
#[test]
fn a_confirm_page_whose_options_are_cut_off_is_still_read() {
    let c = parse_confirm(CONFIRM_14_ROWS).expect("確認頁");
    assert!(confirm_matches(&c.quoted, SECOND));
    assert!(parse_menu(CONFIRM_14_ROWS).is_none(), "不是選單");
    assert!(in_rewind_ui(CONFIRM_14_ROWS));
}

#[test]
fn the_refilled_composer_is_seen_and_cleared() {
    assert!(lifecycle::composer_text("claude", REFILLED).is_some_and(|t| squash(THIRD).contains(&squash(&t))));
    assert_eq!(lifecycle::composer_text("claude", CLEARED), None);
    assert!(lifecycle::composer_text("claude", REFILLED_TAIL).is_some_and(|t| squash(&thirty_lines()).contains(&squash(&t))));
    assert!(!in_rewind_ui(REFILLED_TAIL));
}

/// dim 的建議句不是字：倒回照樣可以開始；同一個位置換成正常樣式（使用者真的打的）就還是有字。
#[test]
fn a_dim_suggestion_is_an_empty_composer_but_typed_text_is_not() {
    assert!(SUGGESTION.contains("\u{1b}[2mInitialize git"), "fixture 形狀變了");
    assert_eq!(lifecycle::composer_text("claude", &screen_text(SUGGESTION)), None, "建議句＝空的輸入列");
    let agm = SUGGESTION.replace("Initialize git", "重建 release 並重啟 daemon");
    assert_eq!(lifecycle::composer_text("claude", &screen_text(&agm)), None);
    let typed = SUGGESTION.replace("\u{1b}[2mInitialize git", "Initialize git");
    assert!(lifecycle::composer_text("claude", &screen_text(&typed)).is_some(), "非 dim＝打的字");
    assert!(!screen_text(SUGGESTION).contains('\u{1b}'), "判讀用的畫面沒有樣式碼");
}

#[test]
fn squash_ignores_whitespace_and_image_placeholders() {
    assert_eq!(squash("a b\n c"), "abc");
    assert_eq!(squash("look [Image #1] here [Image #12]"), "lookhere");
    assert_eq!(squash("[Image #x] stays"), "[Image#x]stays");
}

fn attachment_prompt(text: &str, paths: &[&str]) -> String {
    let header = if paths.len() == 1 { "附加圖片（請讀取這個檔案來查看）：" } else { "附加圖片（請讀取這些檔案來查看）：" };
    format!("{}{header}\n{}", if text.is_empty() { String::new() } else { format!("{text}\n\n") }, paths.join("\n"))
}

fn quoted(text: &str) -> Vec<String> {
    text.lines().map(str::to_owned).collect()
}

#[test]
fn attachment_confirm_requires_identity_when_paths_are_hidden() {
    for paths in [vec!["/project/.agents-manager/attachments/a.png"], vec!["/project/.agents-manager/attachments/a.png", "/project/.agents-manager/attachments/b.png"]] {
        for body in ["saw this 所以這是包含 self-host的吧", "first line\nsecond line"] {
            let target = attachment_prompt(body, &paths);
            let header = target.lines().find(|l| l.starts_with("附加圖片")).unwrap();
            let markers = if paths.len() == 1 { "[Image #1]" } else { "[Image #1][Image #12]" };
            assert!(!confirm_matches(&quoted(&format!("{markers}{body}\n\n{header}")), &target));
            assert!(confirm_matches(&quoted(&format!("{markers}{target}")), &target));
            assert!(!confirm_matches(&quoted(&format!("{markers}{}\n{header}", body.replace(' ', "\n"))), &target));
            for wrong in [format!("{markers}{body} extra\n\n{header}"), format!("{markers}{}\n\n{header}", body.chars().take(4).collect::<String>()), format!("{markers}{body}\n\n{header}\n/other.png")] {
                assert!(!confirm_matches(&quoted(&wrong), &target), "{wrong}");
            }
        }
    }
}

#[test]
fn image_only_confirmation_requires_complete_attachment_identity() {
    let paths = ["/project/.agents-manager/attachments/a.png", "/project/.agents-manager/attachments/b.png"];
    for count in 1..=2 {
        let target = attachment_prompt("", &paths[..count]);
        assert!(entry_matches(&format!("[Image #1]{}…", target.lines().next().unwrap()), &target));
        assert!(confirm_matches(&quoted(&format!("[Image #1][Image #2]{target}")), &target));
        assert!(!confirm_matches(&quoted(target.lines().next().unwrap()), &target));
        assert!(!confirm_matches(&quoted(&target.replace("a.png", "other.png")), &target));
        assert!(!confirm_matches(&quoted(&format!("[Image #1]\n\n{}\n/project/.agents-manager/attachments/", target.lines().next().unwrap())), &target));
    }
    assert!(!confirm_matches(&quoted(&attachment_prompt("", &paths[..1])), &attachment_prompt("", &paths)));
    assert!(!confirm_matches(&quoted("[Image #1]"), ""));
    assert!(!confirm_matches(&quoted(&attachment_prompt("", &[paths[1], paths[0]])), &attachment_prompt("", &paths)));
}

#[test]
fn attachment_normalization_preserves_literal_headings_and_long_body_guards() {
    let target = attachment_prompt("first\nsecond\nthird\nfourth\nfifth", &["/project/a.png"]);
    assert!(!confirm_matches(&quoted("[Image #1]first\nsecond\nthird\nfourth"), &target));
    assert!(!confirm_matches(&quoted("[Image #1]first\nsecond\nthird"), &target));
    let literal = "hello\n\n附加圖片（請讀取這個檔案來查看）：\nthis is prose";
    assert!(!confirm_matches(&quoted("hello\n\n附加圖片（請讀取這個檔案來查看）："), literal));
    assert!(!confirm_matches(&quoted("hello\n\n附加圖片（請讀取這個檔案來查看）：\n/other.png"), "hello"));
    let target = attachment_prompt("hello", &["/project/a.png", "/project/b.png"]);
    assert!(!confirm_matches(&quoted("hello\n\n附加圖片（請讀取這些檔案來查看）：\n/project/a.png"), &target));
}

#[test]
fn composer_cas_only_normalizes_crlf_line_endings() {
    assert!(same_composer("first\r\nsecond", "first\nsecond"));
    assert!(!same_composer("a  b", "a b"));
    assert!(!same_composer("look [Image #1]", "look"));
}

#[derive(Debug, Clone, PartialEq)]
enum Ui {
    Idle,
    Menu { cursor: usize },
    Confirm { entry: usize, option: usize },
}

#[derive(Default)]
struct Faults {
    /// `/rewind` 沒反應（選單不出來）。
    menu_disabled: bool,
    /// 確認頁印的字換成這個。
    confirm_text: Option<String>,
    /// 確認頁一開始游標在第幾個選項。
    start_option: usize,
    /// 確認頁的選項被擠出畫面（矮 pane）。
    hide_options: bool,
    /// 按了 Restore 畫面卡在確認頁。
    stuck_after_restore: bool,
    /// 輸入列一開始就有字。
    composer: Option<String>,
    /// ctrl+c 清掉輸入列之後，接下來幾次讀畫面都看得到「Press Ctrl-C again to exit」。
    ctrl_c_hint_reads: usize,
    /// 輸入列只畫得下最後幾行（矮 pane 放回長訊息時，實機只看得到尾巴）。
    composer_tail: Option<usize>,
    /// 畫面帶樣式（herdr `format: ansi` 讀到的樣子）：每一列前後有樣式碼，輸入列空著時畫 dim 的這句建議。
    styled_hint: Option<String>,
}

static NEXT_ID: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);

struct FakeTui {
    entries: StdMutex<Vec<String>>,
    ui: StdMutex<Ui>,
    composer: StdMutex<String>,
    faults: Faults,
    /// 每一次按鍵／打字。
    log: StdMutex<Vec<String>>,
    restored: StdMutex<Option<usize>>,
    hint_left: StdMutex<usize>,
    /// race point 的 key：每個實例唯一（#573）。
    id: String,
}

impl FakeTui {
    fn new(entries: &[&str], faults: Faults) -> Arc<Self> {
        Arc::new(FakeTui {
            entries: StdMutex::new(entries.iter().map(|s| s.to_string()).collect()),
            ui: StdMutex::new(Ui::Idle),
            composer: StdMutex::new(faults.composer.clone().unwrap_or_default()),
            faults,
            log: StdMutex::new(Vec::new()),
            restored: StdMutex::new(None),
            hint_left: StdMutex::new(0),
            id: format!("fake-tui-{}", NEXT_ID.fetch_add(1, std::sync::atomic::Ordering::Relaxed)),
        })
    }
    fn ui(&self) -> Ui {
        self.ui.lock().unwrap().clone()
    }
    fn restored(&self) -> Option<usize> {
        *self.restored.lock().unwrap()
    }
    fn composer(&self) -> String {
        self.composer.lock().unwrap().clone()
    }
    fn log(&self) -> Vec<String> {
        self.log.lock().unwrap().clone()
    }
    fn close_confirmation(&self) {
        *self.ui.lock().unwrap() = Ui::Idle;
    }

    fn display(e: &str) -> String {
        let first = e.lines().next().unwrap_or("");
        let multi = e.lines().count() > 1;
        if first.chars().count() > 60 {
            format!("{}…", first.chars().take(60).collect::<String>())
        } else if multi {
            format!("{first}…")
        } else {
            first.to_string()
        }
    }

    fn render(&self) -> String {
        let entries = self.entries.lock().unwrap().clone();
        let mut s = String::new();
        for e in &entries {
            for (i, l) in e.lines().enumerate() {
                s.push_str(if i == 0 { "❯ " } else { "  " });
                s.push_str(l);
                s.push('\n');
            }
            s.push_str("\n⏺ OK\n\n");
        }
        match self.ui() {
            Ui::Idle => {
                let c = self.composer();
                s.push_str(&"─".repeat(40));
                s.push('\n');
                if c.is_empty() {
                    s.push_str("❯\n");
                }
                let all: Vec<&str> = c.lines().collect();
                let from = self.faults.composer_tail.map_or(0, |n| all.len().saturating_sub(n));
                for (i, l) in all[from..].iter().enumerate() {
                    s.push_str(if i == 0 { "❯ " } else { "  " });
                    s.push_str(l);
                    s.push('\n');
                }
                s.push_str(&"─".repeat(40));
                let mut hint = self.hint_left.lock().unwrap();
                if *hint > 0 {
                    *hint -= 1;
                    s.push_str("\n  Press Ctrl-C again to exit\n");
                } else {
                    s.push_str("\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n");
                }
            }
            Ui::Menu { cursor } => {
                s.push_str(&"▔".repeat(40));
                s.push_str("\n   Rewind\n\n   Restore the code and/or conversation to the point before…\n\n");
                let top = cursor.saturating_sub(1);
                if top > 0 {
                    s.push_str(&format!("    ↑ {top} more above\n\n"));
                }
                for (i, e) in entries.iter().map(Some).chain(std::iter::once(None)).enumerate().skip(top).take(cursor + 1 - top) {
                    let label = e.map_or_else(|| "(current)".to_string(), |e| Self::display(e));
                    s.push_str(if i == cursor { "   ❯ " } else { "     " });
                    s.push_str(&label);
                    s.push('\n');
                    if e.is_some() {
                        s.push_str("     ⚠ No code restore\n\n");
                    }
                }
                let below = entries.len().saturating_sub(cursor);
                if below > 0 {
                    s.push_str(&format!("    ↓ {below} more below\n"));
                }
                s.push_str("\n   Enter to continue · Esc to cancel\n");
            }
            Ui::Confirm { entry, option } => {
                let text = self.faults.confirm_text.clone().unwrap_or_else(|| entries[entry].clone());
                s.push_str(&"▔".repeat(40));
                s.push_str("\n   Rewind\n\n   Confirm you want to restore the conversation to the point before you sent this message:\n\n");
                for l in text.lines().take(4) {
                    s.push_str(&format!("   │ {l}\n"));
                }
                s.push_str("   │ (42s ago)\n\n   The conversation will be forked.\n   The code will be unchanged.\n\n");
                let shown = if self.faults.hide_options { 0 } else { 4 };
                for (i, o) in ["1. Restore conversation", "2. Summarize from here", "3. Summarize up to here", "4. Never mind"].iter().enumerate().take(shown) {
                    s.push_str(if i == option { "   ❯ " } else { "     " });
                    s.push_str(o);
                    s.push('\n');
                }
            }
        }
        s
    }

    fn key(&self, k: &str) {
        self.log.lock().unwrap().push(k.to_string());
        let len = self.entries.lock().unwrap().len();
        let next = match (self.ui(), k) {
            (Ui::Idle, "Enter") if self.composer() == "/rewind" && !self.faults.menu_disabled => {
                self.composer.lock().unwrap().clear();
                Ui::Menu { cursor: len }
            }
            (Ui::Idle, "ctrl+c") => {
                self.composer.lock().unwrap().clear();
                *self.hint_left.lock().unwrap() = self.faults.ctrl_c_hint_reads;
                Ui::Idle
            }
            (Ui::Menu { cursor }, "Up") => Ui::Menu { cursor: cursor.saturating_sub(1) },
            (Ui::Menu { cursor }, "Down") => Ui::Menu { cursor: (cursor + 1).min(len) },
            (Ui::Menu { cursor }, "Enter") if cursor < len => Ui::Confirm { entry: cursor, option: self.faults.start_option },
            (Ui::Menu { .. }, "Escape") => Ui::Idle,
            (Ui::Confirm { entry, .. }, "Escape") => Ui::Menu { cursor: entry },
            (Ui::Confirm { entry, option }, "Up") => Ui::Confirm { entry, option: option.saturating_sub(1) },
            (Ui::Confirm { entry, option }, "Down") => Ui::Confirm { entry, option: (option + 1).min(3) },
            (Ui::Confirm { entry, option }, "Enter" | "1") if (option == 0 || k == "1") && !self.faults.stuck_after_restore => {
                let text = self.entries.lock().unwrap()[entry].clone();
                self.entries.lock().unwrap().truncate(entry);
                *self.composer.lock().unwrap() = text;
                *self.restored.lock().unwrap() = Some(entry);
                Ui::Idle
            }
            (other, _) => other,
        };
        *self.ui.lock().unwrap() = next;
    }
}

impl Pane for FakeTui {
    fn race_key(&self) -> String {
        self.id.clone()
    }
    fn read(&self) -> BoxFuture<'_, anyhow::Result<String>> {
        Box::pin(async move {
            let plain = self.render();
            let Some(hint) = self.faults.styled_hint.clone() else { return Ok(plain) };
            Ok(plain
                .lines()
                .map(|l| {
                    if l == "❯" {
                        format!("❯\u{a0}\u{1b}[0m\u{1b}[2m{hint}\u{1b}[0m")
                    } else {
                        format!("\u{1b}[0m\u{1b}[38;2;136;136;136m{l}\u{1b}[0m")
                    }
                })
                .collect::<Vec<_>>()
                .join("\n"))
        })
    }
    fn send_text<'a>(&'a self, text: &'a str) -> BoxFuture<'a, anyhow::Result<()>> {
        Box::pin(async move {
            self.log.lock().unwrap().push(format!("text:{text}"));
            if self.ui() == Ui::Idle {
                self.composer.lock().unwrap().push_str(text);
            }
            Ok(())
        })
    }
    fn send_keys<'a>(&'a self, keys: &'a [&'a str]) -> BoxFuture<'a, anyhow::Result<()>> {
        Box::pin(async move {
            for k in keys {
                self.key(k);
            }
            Ok(())
        })
    }
}

const A: &str = "Remember the word APPLE. Reply with just OK.";
const C: &str = "Now a third one about CHERRY.";

/// 假 TUI 畫出來的樣子要跟實機一樣讀得懂，不然下面的狀態機測試是在測假的。
#[tokio::test]
async fn the_fake_tui_renders_what_the_real_parsers_read() {
    let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
    assert!(!in_rewind_ui(&tui.render()) && lifecycle::composer_text("claude", &tui.render()).is_none());
    tui.send_text("/rewind").await.unwrap();
    tui.key("Enter");
    assert_eq!(parse_menu(&tui.render()).unwrap().selected, None);
    tui.key("Up");
    tui.key("Up");
    assert!(entry_matches(parse_menu(&tui.render()).unwrap().selected.as_deref().unwrap(), SECOND));
    tui.key("Enter");
    let c = parse_confirm(&tui.render()).unwrap();
    assert!(confirm_matches(&c.quoted, SECOND));
}

/// 正常路徑：打 `/rewind` → 選單 → 往上兩格到 SECOND → 確認頁字對上 → Restore → 清掉 pane 輸入列。
#[tokio::test]
async fn the_normal_path_restores_the_right_message_and_clears_the_pane() {
    let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
    let done = drive(tui.as_ref(), SECOND, 0).await.unwrap();
    assert!(done.pane_cleared);
    assert_eq!(tui.restored(), Some(1), "倒回到 SECOND 之前");
    assert_eq!(*tui.entries.lock().unwrap(), vec![A.to_string()]);
    assert_eq!(tui.ui(), Ui::Idle);
    assert_eq!(tui.composer(), "", "pane 的輸入列清空（原文交給網頁）");
    assert_eq!(tui.log(), vec!["text:/rewind", "Enter", "Up", "Up", "Enter", "1", "ctrl+c"]);
}

#[tokio::test]
async fn attachment_confirmation_restores_only_after_the_full_body_matches() {
    let target = attachment_prompt("saw this 所以這是包含 self-host的吧", &["/project/a.png"]);
    let heading = "附加圖片（請讀取這個檔案來查看）：";
    for (body, succeeds) in [("saw this 所以這是包含 self-host的吧", true), ("saw this 所以這是包含", false)] {
        let tui = FakeTui::new(&[A, &target, C], Faults {
            confirm_text: Some(format!("[Image #1]{body}\n\n{heading}")),
            ..Default::default()
        });
        let result = drive_with_identity(tui.as_ref(), &target, 0, true).await;
        if succeeds {
            assert!(result.unwrap().pane_cleared);
            assert_eq!(tui.restored(), Some(1));
        } else {
            assert!(matches!(result, Err(Fail::TextMismatch(_))));
            assert_eq!(tui.restored(), None);
            assert!(!tui.log().iter().any(|k| k == "1"));
        }
    }
}

#[tokio::test]
async fn hidden_attachment_paths_require_a_unique_cli_candidate_too() {
    let target = attachment_prompt("same body", &["/project/a.png"]);
    let other = attachment_prompt("same body", &["/project/b.png"]);
    let tui = FakeTui::new(&[&other, &target], Faults {
        confirm_text: Some("[Image #1]same body\n\n附加圖片（請讀取這個檔案來查看）：".into()),
        ..Default::default()
    });
    assert!(matches!(drive_with_identity(tui.as_ref(), &target, 0, true).await, Err(Fail::TextMismatch(_))));
    assert_eq!(tui.restored(), None);
    assert!(!tui.log().iter().any(|k| k == "1"));
}

#[tokio::test]
async fn image_only_confirmation_with_two_paths_can_rewind() {
    let target = attachment_prompt("", &["/project/a.png", "/project/b.png"]);
    let tui = FakeTui::new(&[A, &target, C], Faults {
        confirm_text: Some(format!("[Image #1][Image #2]{target}")),
        ..Default::default()
    });
    assert!(drive(tui.as_ref(), &target, 0).await.unwrap().pane_cleared);
    assert_eq!(tui.restored(), Some(1));
}

/// 長的訊息放回輸入列時只看得到尾巴幾行：那也是目標的一段，照樣清掉。
#[tokio::test]
async fn a_long_refill_seen_only_by_its_tail_is_still_cleared() {
    let long = thirty_lines();
    let tui = FakeTui::new(&[A, &long, C], Faults { composer_tail: Some(3), ..Default::default() });
    let done = drive(tui.as_ref(), &long, 0).await.unwrap();
    assert!(done.pane_cleared);
    assert_eq!(tui.composer(), "");
}

/// 清掉輸入列之後 claude 會顯示「Press Ctrl-C again to exit」幾秒：等它消失才回（呼叫端還握著 bot 鎖），
/// 這段時間裡別的路徑再送一個 ctrl+c 會把 claude 關掉。
#[tokio::test]
async fn it_waits_for_the_ctrl_c_hint_to_go_away_before_returning() {
    let tui = FakeTui::new(&[A, SECOND, C], Faults { ctrl_c_hint_reads: 5, ..Default::default() });
    drive(tui.as_ref(), SECOND, 0).await.unwrap();
    assert_eq!(*tui.hint_left.lock().unwrap(), 0, "回來的時候提示已經不在了");
    assert!(!tui.render().contains("Press Ctrl-C again"));
}

/// 帶樣式的畫面、輸入列畫著 dim 的建議句（2026-09-24 AGM：上線前的版本讀純文字，會把它當成有字擋掉）：照樣倒得成，
/// 選單、確認頁、倒回後的輸入列都讀得懂。
#[tokio::test]
async fn a_styled_screen_with_a_dim_suggestion_can_still_rewind() {
    let tui = FakeTui::new(&[A, SECOND, C], Faults { styled_hint: Some("重建 release 並重啟 daemon".into()), ..Default::default() });
    let done = drive(tui.as_ref(), SECOND, 0).await.unwrap();
    assert!(done.pane_cleared);
    assert_eq!(tui.restored(), Some(1));
}

/// 帶樣式的畫面、輸入列裡是真的字（沒有 dim）：還是 `composer_busy`，一個字都不打。
#[tokio::test]
async fn a_styled_screen_with_typed_text_is_still_busy() {
    let tui = FakeTui::new(&[A, SECOND], Faults { styled_hint: Some("unused".into()), composer: Some("half typed".into()), ..Default::default() });
    assert_eq!(drive(tui.as_ref(), SECOND, 0).await.unwrap_err(), Fail::ComposerBusy);
    assert!(tui.log().is_empty());
}

/// 真的 pane 要帶樣式讀（`format: ansi`），不然分不出建議句。
#[tokio::test]
async fn the_real_pane_is_read_with_styles() {
    let e = tt::env().await;
    e.herdr.set_screen("w1:p1", SUGGESTION);
    let pane = HerdrPane { client: e.app.herdr.clone(), pane_id: "w1:p1".into() };
    let raw = pane.read().await.unwrap();
    let read = e.herdr.calls_to("pane.read").pop().expect("pane.read");
    assert_eq!(read["format"], "ansi", "{read}");
    assert_eq!(lifecycle::composer_text("claude", &screen_text(&raw)), None, "讀回來的建議句判成空的輸入列");
}

/// 確認頁的字對不上：Esc 退出，**絕不選 Restore**。
#[tokio::test]
async fn a_confirm_page_with_other_text_backs_out_without_restoring() {
    let tui = FakeTui::new(&[A, SECOND, C], Faults { confirm_text: Some("Something else entirely".into()), ..Default::default() });
    let err = drive(tui.as_ref(), SECOND, 0).await.unwrap_err();
    assert!(matches!(err, Fail::TextMismatch(ref s) if s.contains("Something else")), "{err:?}");
    assert_eq!(tui.restored(), None, "沒有 Restore");
    assert_eq!(tui.ui(), Ui::Idle, "退回閒著的畫面");
    assert_eq!(tui.entries.lock().unwrap().len(), 3, "對話一則都沒少");
    let log = tui.log();
    let confirm_at = log.iter().rposition(|k| k == "Enter").unwrap();
    assert!(log[confirm_at + 1..].iter().all(|k| k == "Escape"), "進確認頁之後只按了 Esc：{log:?}");
    assert!(!log.iter().any(|k| k == "1"), "沒有按 1（Restore）");
}

#[tokio::test]
async fn a_confirmation_that_closes_before_restore_does_not_get_a_stale_one() {
    let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
    let racing_tui = tui.clone();
    lifecycle::race_point::arm("rewind_before_restore", &tui.race_key(), move || async move {
        racing_tui.close_confirmation();
    });

    assert_eq!(drive(tui.as_ref(), SECOND, 0).await.unwrap_err(), Fail::ConfirmNotShown);
    assert_eq!(tui.restored(), None);
    assert!(!tui.log().contains(&"1".to_string()), "沒有把選擇鍵送進離開後的畫面");
}

/// #573：race point 掛在某一個 pane 上，別的 pane 倒同一句話時不能把它拿走——以前 key 是目標文字，
/// 平行跑的其他測試也倒 SECOND，先走到那一點的就把 hook 吃掉，上面那條間歇紅。
#[tokio::test]
async fn a_race_hook_armed_for_one_pane_is_not_taken_by_another_pane_rewinding_the_same_words() {
    let mine = FakeTui::new(&[A, SECOND, C], Faults::default());
    let other = FakeTui::new(&[A, SECOND, C], Faults::default());
    let racing = mine.clone();
    lifecycle::race_point::arm("rewind_before_restore", &mine.race_key(), move || async move {
        racing.close_confirmation();
    });

    drive(other.as_ref(), SECOND, 0).await.unwrap();
    assert_eq!(other.restored(), Some(1), "別的 pane 照常倒回");
    assert_eq!(drive(mine.as_ref(), SECOND, 0).await.unwrap_err(), Fail::ConfirmNotShown, "hook 還留給掛它的那個 pane");
    assert_eq!(mine.restored(), None);
}

/// 選 Restore 用 `1`，不靠游標：游標停在別的選項、或選項整組被擠出畫面（矮 pane）都一樣選到 Restore。
#[tokio::test]
async fn restore_is_chosen_by_number_not_by_where_the_cursor_is() {
    let tui = FakeTui::new(&[A, SECOND, C], Faults { start_option: 3, ..Default::default() });
    drive(tui.as_ref(), SECOND, 0).await.unwrap();
    assert_eq!(tui.restored(), Some(1));
    let tui = FakeTui::new(&[A, SECOND, C], Faults { hide_options: true, ..Default::default() });
    drive(tui.as_ref(), SECOND, 0).await.unwrap();
    assert_eq!(tui.restored(), Some(1));
}

/// `/rewind` 沒出選單：逾時、清掉打進去的 `/rewind`，什麼都沒倒。
#[tokio::test]
async fn a_menu_that_never_appears_times_out_and_leaves_the_composer_clean() {
    let tui = FakeTui::new(&[A, SECOND], Faults { menu_disabled: true, ..Default::default() });
    assert_eq!(drive(tui.as_ref(), SECOND, 0).await.unwrap_err(), Fail::MenuNotShown);
    assert_eq!(tui.composer(), "", "打進去的 /rewind 被清掉");
    assert_eq!(tui.restored(), None);
}

/// 一路往上到頂都沒有：退出，回錯。
#[tokio::test]
async fn a_message_not_in_the_menu_is_not_found() {
    let tui = FakeTui::new(&[A, SECOND], Faults::default());
    assert_eq!(drive(tui.as_ref(), "never sent", 0).await.unwrap_err(), Fail::NotInMenu);
    assert_eq!(tui.ui(), Ui::Idle);
    assert_eq!(tui.restored(), None);
}

/// 輸入列有字：一個字都不打。
#[tokio::test]
async fn a_busy_composer_is_left_alone() {
    let tui = FakeTui::new(&[A], Faults { composer: Some("half typed".into()), ..Default::default() });
    assert_eq!(drive(tui.as_ref(), A, 0).await.unwrap_err(), Fail::ComposerBusy);
    assert!(tui.log().is_empty());
    assert_eq!(tui.composer(), "half typed");
}

/// 同一句送過兩次：跳過較新的那一則，倒到舊的那一則。
#[tokio::test]
async fn the_same_words_twice_skip_the_newer_one() {
    let tui = FakeTui::new(&[A, "again", SECOND, "again"], Faults::default());
    drive(tui.as_ref(), "again", 1).await.unwrap();
    assert_eq!(tui.restored(), Some(1));
    let tui = FakeTui::new(&[A, "again", SECOND, "again"], Faults::default());
    drive(tui.as_ref(), "again", 0).await.unwrap();
    assert_eq!(tui.restored(), Some(3));
}

/// 按了 Restore 畫面沒離開：不知道倒了沒有，照實回報。
#[tokio::test]
async fn a_restore_that_does_not_leave_the_ui_is_unconfirmed() {
    let tui = FakeTui::new(&[A, SECOND], Faults { stuck_after_restore: true, ..Default::default() });
    assert_eq!(drive(tui.as_ref(), SECOND, 0).await.unwrap_err(), Fail::Unconfirmed);
}

struct Rig {
    e: tt::Env,
    bot: String,
    run: String,
    ids: Vec<String>,
}

async fn insert_msgs(app: &Arc<App>, bot: &str, msgs: &[(&str, &str)]) -> Vec<String> {
    let conv = db::conversation_id(&app.db, bot).await.unwrap();
    let mut ids = Vec::new();
    for (role, text) in msgs {
        let id = db::ulid();
        sqlx::query("INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES (?,?,?,?,'hook',?)")
            .bind(&id)
            .bind(&conv)
            .bind(role)
            .bind(text)
            .bind(db::now())
            .execute(&app.db)
            .await
            .unwrap();
        ids.push(id);
    }
    ids
}

/// 一顆跑著、閒著的 claude，網頁上有 A／SECOND／C 三則與回覆。
async fn rig() -> Rig {
    let e = tt::env().await;
    let bot = tt::claude_bot(&e.app, &e.project_id, "rw").await;
    let run = tt::fake_run(&e.app, &bot.id).await;
    let ids = insert_msgs(&e.app, &bot.id, &[("user", A), ("assistant", "OK"), ("user", SECOND), ("assistant", "OK"), ("user", C), ("assistant", "OK")]).await;
    Rig { bot: bot.id, run, ids, e }
}

async fn call(r: &Rig, id: &str, tui: &Arc<FakeTui>) -> LcResult<Value> {
    rewind(&r.e.app, &r.bot, id, Some(tui.clone() as Arc<dyn Pane>)).await
}

fn reason(e: LcError) -> String {
    match e {
        LcError::Conflict(v) => v["reason"].as_str().unwrap_or_default().to_string(),
        other => format!("{other:?}"),
    }
}

async fn rewound(r: &Rig) -> Vec<bool> {
    let mut out = Vec::new();
    for id in &r.ids {
        let at: Option<String> = sqlx::query_scalar("SELECT rewound_at FROM messages WHERE id = ?").bind(id).fetch_one(&r.e.app.db).await.unwrap();
        out.push(at.is_some());
    }
    out
}

/// 整條路：倒回 SECOND，那一則與之後的標成倒回（不刪），原文回給前端，pane 標成打過字，對話多一則說明。
#[tokio::test]
async fn a_rewind_marks_that_message_and_later_and_returns_its_text() {
    let r = rig().await;
    let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
    let out = call(&r, &r.ids[2], &tui).await.unwrap();
    assert_eq!(out["text"], SECOND);
    assert_eq!(out["hidden"], 4);
    assert_eq!(out["pane_cleared"], true);
    assert_eq!(tui.restored(), Some(1));
    assert_eq!(rewound(&r).await, vec![false, false, true, true, true, true]);
    let typed: i64 = sqlx::query_scalar("SELECT pane_typed FROM runs WHERE id = ?").bind(&r.run).fetch_one(&r.e.app.db).await.unwrap();
    assert_eq!(typed, 1, "對 pane 打過字要記下來");
    let conv = db::conversation_id(&r.e.app.db, &r.bot).await.unwrap();
    let note: String = sqlx::query_scalar("SELECT content FROM messages WHERE conversation_id = ? AND role = 'system' ORDER BY rowid DESC LIMIT 1")
        .bind(&conv)
        .fetch_one(&r.e.app.db)
        .await
        .unwrap();
    assert!(note.contains("已倒回"), "{note}");
    assert_eq!(reason(call(&r, &r.ids[2], &tui).await.unwrap_err()), "already_rewound");
}

#[tokio::test]
async fn a_unique_attachment_message_can_restore_with_hidden_paths() {
    for paths in [vec!["/project/a.png"], vec!["/project/a.png", "/project/b.png"]] {
        let r = rig().await;
        let target = attachment_prompt("look here", &paths);
        let ids = insert_msgs(&r.e.app, &r.bot, &[("user", &target)]).await;
        let hidden = target.lines().take(3).collect::<Vec<_>>().join("\n");
        let tui = FakeTui::new(&[A, SECOND, C, &target], Faults {
            confirm_text: Some(format!("[Image #1]{hidden}")), ..Default::default()
        });
        assert!(call(&r, &ids[0], &tui).await.is_ok());
        assert_eq!(tui.restored(), Some(3));
    }
}

#[tokio::test]
async fn same_body_with_different_images_does_not_restore_without_path_identity() {
    let r = rig().await;
    let older = attachment_prompt("same body", &["/project/a.png"]);
    let target = attachment_prompt("same body", &["/project/b.png"]);
    let ids = insert_msgs(&r.e.app, &r.bot, &[("user", &older), ("user", &target)]).await;
    let tui = FakeTui::new(&[A, SECOND, C, &older, &target], Faults {
        confirm_text: Some("[Image #1]same body\n\n附加圖片（請讀取這個檔案來查看）：".into()),
        ..Default::default()
    });
    assert_eq!(reason(call(&r, &ids[1], &tui).await.unwrap_err()), "text_mismatch");
    assert_eq!(tui.restored(), None);
    assert!(!tui.log().iter().any(|k| k == "1"));
    let tui = FakeTui::new(&[A, SECOND, C, &older, &target], Faults::default());
    assert!(call(&r, &ids[1], &tui).await.is_ok());
    assert_eq!(tui.restored(), Some(4));
}

#[tokio::test]
async fn an_interrupted_attachment_cannot_shift_skip_to_an_older_different_image() {
    let r = rig().await;
    let older = attachment_prompt("same body", &["/project/a.png"]);
    let target = attachment_prompt("same body", &["/project/b.png"]);
    let dropped = attachment_prompt("same body", &["/project/c.png"]);
    let ids = insert_msgs(&r.e.app, &r.bot, &[("user", &older), ("user", &target), ("user", &dropped)]).await;
    turn_for(&r, &ids[2], "failed").await;
    let tui = FakeTui::new(&[A, SECOND, C, &older, &target], Faults {
        confirm_text: Some("[Image #1]same body\n\n附加圖片（請讀取這個檔案來查看）：".into()),
        ..Default::default()
    });
    assert_eq!(reason(call(&r, &ids[1], &tui).await.unwrap_err()), "text_mismatch");
    assert_eq!(tui.restored(), None);
    assert!(!tui.log().iter().any(|k| k == "1"));
    let marked: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM messages WHERE rewound_at IS NOT NULL")
        .fetch_one(&r.e.app.db).await.unwrap();
    assert_eq!(marked, 0);
}

#[tokio::test]
async fn an_interrupted_target_is_ambiguous_even_with_only_one_cli_candidate() {
    let r = rig().await;
    let older = attachment_prompt("same body", &["/project/a.png"]);
    let target = attachment_prompt("same body", &["/project/b.png"]);
    let ids = insert_msgs(&r.e.app, &r.bot, &[("user", &older), ("user", &target)]).await;
    turn_for(&r, &ids[1], "failed").await;
    let tui = FakeTui::new(&[A, SECOND, C, &older], Faults {
        confirm_text: Some("[Image #1]same body\n\n附加圖片（請讀取這個檔案來查看）：".into()),
        ..Default::default()
    });
    assert_eq!(reason(call(&r, &ids[1], &tui).await.unwrap_err()), "text_mismatch");
    assert_eq!(tui.restored(), None);
    assert!(!tui.log().iter().any(|k| k == "1"));
}

/// #656：第二次倒回在第一次還握著鎖、還沒標記時就通過了鎖外的檢查。進鎖後必須重讀，不能再按一次 Restore。
#[tokio::test]
async fn a_second_rewind_of_the_same_message_does_not_drive_the_pane_again() {
    let r = rig().await;
    let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
    let (tx, rx) = tokio::sync::oneshot::channel();
    let app = r.e.app.clone();
    let bot = r.bot.clone();
    let msg = r.ids[2].clone();
    let racing = tui.clone();
    let locked_key = bot.clone();
    lifecycle::race_point::arm("rewind_locked", &locked_key, move || async move {
        let (gone, saw) = tokio::sync::oneshot::channel();
        let before_key = bot.clone();
        lifecycle::race_point::arm("rewind_before_lock", &before_key, move || async move {
            let _ = gone.send(());
        });
        let app2 = app.clone();
        let bot2 = bot.clone();
        let msg2 = msg.clone();
        tokio::spawn(async move {
            let out = rewind(&app2, &bot2, &msg2, Some(racing.clone() as Arc<dyn Pane>)).await;
            let _ = tx.send(out);
        });
        let _ = saw.await;
    });
    call(&r, &r.ids[2], &tui).await.unwrap();
    let second = rx.await.expect("第二次有跑完");
    assert_eq!(reason(second.unwrap_err()), "already_rewound");
    assert_eq!(tui.restored(), Some(1), "只 Restore 了一次");
}

/// 確認頁對不上：409、訊息一則都不標。
#[tokio::test]
async fn a_failed_rewind_marks_nothing() {
    let r = rig().await;
    let tui = FakeTui::new(&[A, SECOND, C], Faults { confirm_text: Some("other".into()), ..Default::default() });
    assert_eq!(reason(call(&r, &r.ids[2], &tui).await.unwrap_err()), "text_mismatch");
    assert_eq!(rewound(&r).await, vec![false; 6]);
}

#[tokio::test]
async fn codex_and_grok_are_unsupported() {
    let r = rig().await;
    for kind in ["codex", "grok"] {
        sqlx::query("UPDATE bots SET kind = ? WHERE id = ?").bind(kind).bind(&r.bot).execute(&r.e.app.db).await.unwrap();
        let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
        assert_eq!(reason(call(&r, &r.ids[2], &tui).await.unwrap_err()), "unsupported_kind");
        assert!(tui.log().is_empty(), "一個鍵都沒按");
    }
}

/// 使用者自己 default session 的 pane 只觀察、不代打（SPEC §6.5.1）。
#[tokio::test]
async fn a_bot_from_the_users_default_session_is_not_driven() {
    let r = rig().await;
    sqlx::query("UPDATE bots SET herdr_session = 'default' WHERE id = ?").bind(&r.bot).execute(&r.e.app.db).await.unwrap();
    let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
    assert_eq!(reason(call(&r, &r.ids[2], &tui).await.unwrap_err()), "default_session");
    assert!(tui.log().is_empty());
}

/// 正在忙（跑回合、卡提問、有在飛的回合）：一個鍵都不按。
#[tokio::test]
async fn a_busy_bot_is_refused_before_any_key() {
    let r = rig().await;
    for status in ["working", "blocked"] {
        sqlx::query("UPDATE runs SET agent_status = ? WHERE id = ?").bind(status).bind(&r.run).execute(&r.e.app.db).await.unwrap();
        let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
        assert_eq!(reason(call(&r, &r.ids[2], &tui).await.unwrap_err()), "not_idle");
        assert!(tui.log().is_empty());
    }
    sqlx::query("UPDATE runs SET agent_status = 'idle' WHERE id = ?").bind(&r.run).execute(&r.e.app.db).await.unwrap();
    let conv = db::conversation_id(&r.e.app.db, &r.bot).await.unwrap();
    sqlx::query("INSERT INTO turns (id, conversation_id, run_id, origin, status, created_at) VALUES (?,?,?,'web','in_flight',?)")
        .bind(db::ulid())
        .bind(&conv)
        .bind(&r.run)
        .bind(db::now())
        .execute(&r.e.app.db)
        .await
        .unwrap();
    let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
    assert_eq!(reason(call(&r, &r.ids[2], &tui).await.unwrap_err()), "not_idle");
    assert!(tui.log().is_empty());
    assert_eq!(rewound(&r).await, vec![false; 6]);
}

/// 找不到訊息、不是使用者訊息、別顆 bot 的訊息。
#[tokio::test]
async fn messages_that_cannot_be_rewound_are_refused() {
    let r = rig().await;
    let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
    assert!(matches!(call(&r, "nope", &tui).await.unwrap_err(), LcError::NotFound(_)));
    assert_eq!(reason(call(&r, &r.ids[1], &tui).await.unwrap_err()), "not_a_user_message");
    let other = tt::claude_bot(&r.e.app, &r.e.project_id, "other").await;
    let res = rewind(&r.e.app, &other.id, &r.ids[2], Some(tui.clone() as Arc<dyn Pane>)).await;
    assert!(matches!(res, Err(LcError::NotFound(_))));
    assert!(tui.log().is_empty());
}

/// 同一句在網頁上送過兩次：倒較舊那一則時，較新那則要在選單上跳過。
#[tokio::test]
async fn an_older_duplicate_is_found_past_the_newer_one() {
    let e = tt::env().await;
    let bot = tt::claude_bot(&e.app, &e.project_id, "dup").await;
    tt::fake_run(&e.app, &bot.id).await;
    let ids = insert_msgs(&e.app, &bot.id, &[("user", A), ("user", "again"), ("user", SECOND), ("user", "again")]).await;
    let tui = FakeTui::new(&[A, "again", SECOND, "again"], Faults::default());
    rewind(&e.app, &bot.id, &ids[1], Some(tui.clone() as Arc<dyn Pane>)).await.unwrap();
    assert_eq!(tui.restored(), Some(1), "倒的是第一個 again，不是最後那個");
}

/// 把 `msg` 掛到一筆 `status` 的回合上（被中斷的是 `failed`、沒有 assistant 回覆）。
async fn turn_for(r: &Rig, msg: &str, status: &str) -> String {
    let conv = db::conversation_id(&r.e.app.db, &r.bot).await.unwrap();
    let turn = db::ulid();
    sqlx::query("INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at) VALUES (?,?,'web',?,'ok',NULL,?)")
        .bind(&turn)
        .bind(&conv)
        .bind(status)
        .bind(db::now())
        .execute(&r.e.app.db)
        .await
        .unwrap();
    sqlx::query("UPDATE messages SET turn_id = ? WHERE id = ?").bind(&turn).bind(msg).execute(&r.e.app.db).await.unwrap();
    turn
}

/// 2026-09-29 使用者（console-rpa 的「pl」）：送出後還沒輸出就被中斷，claude 把它拿出對話、原文放回輸入列，
/// `/rewind` 選單裡沒有它。倒回它＝清掉放回來的原文、標記，原文交回網頁；不去按 Restore。
#[tokio::test]
async fn a_prompt_interrupted_before_any_output_rewinds_by_clearing_its_refill() {
    let r = rig().await;
    let ids = insert_msgs(&r.e.app, &r.bot, &[("user", "pl")]).await;
    turn_for(&r, &ids[0], "failed").await;
    let tui = FakeTui::new(&[A, SECOND, C], Faults { composer: Some("pl".into()), ..Default::default() });
    let out = call(&r, &ids[0], &tui).await.unwrap();
    assert_eq!((out["text"].as_str(), out["hidden"].as_i64(), out["pane_cleared"].as_bool()), (Some("pl"), Some(1), Some(true)));
    assert_eq!(tui.composer(), "", "放回來的原文清掉，下一則才不會接在後面");
    assert_eq!(tui.restored(), None, "沒按 Restore");
    assert_eq!(rewound(&r).await, vec![false; 6], "之前的都不動");

    let r = rig().await;
    let ids = insert_msgs(&r.e.app, &r.bot, &[("user", "pl")]).await;
    turn_for(&r, &ids[0], "failed").await;
    let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
    assert_eq!(call(&r, &ids[0], &tui).await.unwrap()["text"], "pl");
}

/// 被丟掉的那一則後面還有在對話裡的：倒回到那一則之前（被丟掉的本來就不在）。
#[tokio::test]
async fn a_dropped_prompt_followed_by_real_ones_rewinds_to_the_next_real_one() {
    let r = rig().await;
    let ids = insert_msgs(&r.e.app, &r.bot, &[("user", "pl"), ("user", "later one"), ("assistant", "OK")]).await;
    turn_for(&r, &ids[0], "failed").await;
    turn_for(&r, &ids[1], "completed").await;
    let tui = FakeTui::new(&[A, SECOND, C, "later one"], Faults::default());
    let out = call(&r, &ids[0], &tui).await.unwrap();
    assert_eq!(out["text"], "pl");
    assert_eq!(out["hidden"], 3, "pl、later one 與它的回覆");
    assert_eq!(tui.restored(), Some(3), "倒到 later one 之前");
}

/// 回合有回覆（不是被丟掉的）卻在選單上找不到：照舊回錯，不猜。
#[tokio::test]
async fn a_prompt_with_a_reply_missing_from_the_menu_still_fails() {
    let r = rig().await;
    let turn = turn_for(&r, &r.ids[2], "failed").await;
    sqlx::query("UPDATE messages SET turn_id = ? WHERE id = ?").bind(&turn).bind(&r.ids[3]).execute(&r.e.app.db).await.unwrap();
    let tui = FakeTui::new(&[A, C], Faults::default());
    assert_eq!(reason(call(&r, &r.ids[2], &tui).await.unwrap_err()), "not_in_menu");
    assert_eq!(rewound(&r).await, vec![false; 6]);
}

/// 2026-10-01（cf-ox-2）：輸入列有字時倒回連兩次失敗，只叫人去終端清。409 要帶那段字，
/// 使用者看過按「清掉再倒回」就清掉再倒；框裡換了字就不動（`composer_changed`）。
#[tokio::test(flavor = "current_thread")]
async fn a_busy_composer_is_shown_and_can_be_cleared_on_request() {
    let (logs, _guard) = crate::config_audit::capture::start();
    let r = rig().await;
    let busy = || FakeTui::new(&[A, SECOND, C], Faults { composer: Some("half typed".into()), ..Default::default() });

    let tui = busy();
    match call(&r, &r.ids[2], &tui).await.unwrap_err() {
        LcError::Conflict(v) => {
            assert_eq!(v["reason"], "composer_busy");
            assert_eq!(v["draft"], "half typed", "把框裡那段帶回去給人看");
        }
        other => panic!("{other:?}"),
    }
    let log = logs.text();
    assert!(log.contains("bot=\"rw\""), "要保留 bot metadata：{log}");
    assert!(log.contains("reason=\"composer_busy\""), "要保留失敗原因：{log}");
    assert!(log.contains("composer_present=true"), "只記草稿是否存在：{log}");
    assert!(log.contains("composer_chars=10"), "只記草稿長度：{log}");
    assert!(!log.contains("half typed"), "未送出的草稿不能進 daemon log：{log}");
    assert_eq!(tui.composer(), "half typed", "沒要求清就不動");

    let tui = busy();
    let wrong = rewind_with(&r.e.app, &r.bot, &r.ids[2], Some(tui.clone() as Arc<dyn Pane>), Some("something else".into())).await;
    match wrong.unwrap_err() {
        LcError::Conflict(v) => {
            assert_eq!(v["reason"], "composer_changed");
            assert_eq!(v["draft"], "half typed", "composer_changed 仍將目前草稿交給 UI 確認");
        }
        other => panic!("{other:?}"),
    }
    assert_eq!(tui.composer(), "half typed", "字對不上就不清");
    assert_eq!(rewound(&r).await, vec![false; 6]);

    for (current, expect) in [("a  b", "a b"), ("look here [Image #1]", "look here")] {
        let tui = FakeTui::new(&[A, SECOND, C], Faults { composer: Some(current.into()), ..Default::default() });
        let changed = rewind_with(&r.e.app, &r.bot, &r.ids[2], Some(tui.clone() as Arc<dyn Pane>), Some(expect.into())).await.unwrap_err();
        assert_eq!(reason(changed), "composer_changed", "current={current:?}, expect={expect:?}");
        assert_eq!(tui.composer(), current, "CAS 不符時保留目前輸入列");
        assert!(tui.log().is_empty(), "CAS 不符時不能送 ctrl+c: {:?}", tui.log());
    }

    let tui = busy();
    let out = rewind_with(&r.e.app, &r.bot, &r.ids[2], Some(tui.clone() as Arc<dyn Pane>), Some("half typed".into())).await.unwrap();
    assert_eq!(out["text"], SECOND);
    assert_eq!(tui.restored(), Some(1), "清掉之後照常倒回");
    assert_eq!(rewound(&r).await, vec![false, false, true, true, true, true]);
}

fn conflict_body(e: LcError) -> Value {
    match e {
        LcError::Conflict(v) => v,
        other => panic!("{other:?}"),
    }
}

/// #737 後續：輸入列的草稿裡有空白列（兩段之間空一行）時，`composer_text` 讀到第一個空白列就停，409 的 `draft` 只有前半段；
/// 使用者只看得到前半段按「清掉再倒回」，CAS 拿前半段比前半段「相同」，ctrl+c 卻把整段（含沒看過的後半）清掉。
/// 草稿要整段讀得到：給人看的、CAS 比的、被清掉的是同一段字。
#[tokio::test(flavor = "current_thread")]
async fn a_draft_with_a_blank_row_is_shown_and_compared_whole() {
    let r = rig().await;
    let draft = "first paragraph\n\nsecond paragraph the user never saw";
    let tui = FakeTui::new(&[A, SECOND, C], Faults { composer: Some(draft.into()), ..Default::default() });
    let body = conflict_body(call(&r, &r.ids[2], &tui).await.unwrap_err());
    assert_eq!(body["reason"], "composer_busy");
    assert_eq!(body["draft"], draft, "409 的 draft 要是整段，不是讀到第一個空白列就停");

    let partial = rewind_with(&r.e.app, &r.bot, &r.ids[2], Some(tui.clone() as Arc<dyn Pane>), Some("first paragraph".into())).await.unwrap_err();
    assert_eq!(reason(partial), "composer_changed");
    assert_eq!(tui.composer(), draft, "CAS 不符就不動");
    assert!(tui.log().is_empty(), "不能送 ctrl+c：{:?}", tui.log());

    let out = rewind_with(&r.e.app, &r.bot, &r.ids[2], Some(tui.clone() as Arc<dyn Pane>), Some(draft.into())).await.unwrap();
    assert_eq!(out["text"], SECOND);
    assert_eq!(out["pane_cleared"], true);
}

/// CAS 的各種「看起來一樣」：CRLF 只在換行上算一樣；全形空白、兩張圖片佔位的差異、順序、換行與空格都算不同（不換行空白在 herdr 讀進來時就換成空格，見 `nbsp_to_space`，CAS 看不到那個差別，也沒有內容上的差別）；
/// 完全相同（含全形空白、多張圖片）才清。
#[tokio::test(flavor = "current_thread")]
async fn composer_cas_distinguishes_wide_spaces_nbsp_and_image_placeholders() {
    let r = rig().await;
    let two_images = "[Image #1] [Image #2] compare these";
    for (current, expect) in [
        ("你好\u{3000}世界", "你好 世界"),
        ("你好 世界", "你好\u{3000}世界"),
        (two_images, "[Image #1] compare these"),
        (two_images, "[Image #2] [Image #1] compare these"),
        (two_images, "[Image #1][Image #2] compare these"),
        ("line one\nline two", "line one line two"),
    ] {
        let tui = FakeTui::new(&[A, SECOND, C], Faults { composer: Some(current.into()), ..Default::default() });
        let err = rewind_with(&r.e.app, &r.bot, &r.ids[2], Some(tui.clone() as Arc<dyn Pane>), Some(expect.into())).await.unwrap_err();
        assert_eq!(reason(err), "composer_changed", "current={current:?}, expect={expect:?}");
        assert_eq!(tui.composer(), current);
        assert!(tui.log().is_empty(), "{:?}", tui.log());
    }
    for same in ["你好\u{3000}世界", two_images, "line one\r\nline two"] {
        let r = rig().await;
        let shown = same.replace("\r\n", "\n");
        let tui = FakeTui::new(&[A, SECOND, C], Faults { composer: Some(shown), ..Default::default() });
        let out = rewind_with(&r.e.app, &r.bot, &r.ids[2], Some(tui.clone() as Arc<dyn Pane>), Some(same.into())).await.unwrap();
        assert_eq!(out["rewound"], true, "{same:?}");
    }
}

/// #736 的其他路徑：被中斷的那則走 `rewind_dropped`，輸入列裡是別的字（使用者的草稿）時只能記「有字、幾個字」，
/// 不能記內容；API 錯誤本體帶 `draft` 給操作的人看是功能本身，log 不行。
#[tokio::test(flavor = "current_thread")]
async fn a_foreign_draft_met_while_clearing_a_dropped_refill_never_reaches_the_log() {
    let (logs, _guard) = crate::config_audit::capture::start();
    let r = rig().await;
    let ids = insert_msgs(&r.e.app, &r.bot, &[("user", "pl")]).await;
    turn_for(&r, &ids[0], "failed").await;
    let secret = "sk-live-0123456789abcdef password hunter2";
    let tui = FakeTui::new(&[A, SECOND, C], Faults { composer: Some(secret.into()), ..Default::default() });
    let body = conflict_body(call(&r, &ids[0], &tui).await.unwrap_err());
    assert_eq!(body["reason"], "composer_busy");
    assert_eq!(body["draft"], secret, "給操作的人看的草稿照舊在回應裡");
    assert_eq!(tui.composer(), secret, "不是放回來的原文就不清");
    let log = logs.text();
    assert!(log.contains("composer_present=true") && log.contains(&format!("composer_chars={}", secret.chars().count())), "{log}");
    for needle in ["sk-live", "hunter2", "0123456789"] {
        assert!(!log.contains(needle), "草稿內容不能進 log（{needle}）：{log}");
    }
}

/// rig 那三則的 transcript：u1(A) → a1 → u2(SECOND) → a2 → u3(C) → a3，最後是 CLI 自己補的 last-prompt。
fn transcript_of_rig(sid: &str) -> String {
    let user = |u: &str, p: Option<&str>, text: &str| {
        json!({"type": "user", "uuid": u, "parentUuid": p, "sessionId": sid, "message": {"role": "user", "content": text}}).to_string()
    };
    let reply = |u: &str, p: &str| {
        json!({"type": "assistant", "uuid": u, "parentUuid": p, "sessionId": sid, "message": {"role": "assistant", "content": [{"type": "text", "text": "OK"}]}})
            .to_string()
    };
    [
        user("u1", None, A),
        reply("a1", "u1"),
        user("u2", Some("a1"), SECOND),
        reply("a2", "u2"),
        user("u3", Some("a2"), C),
        reply("a3", "u3"),
        json!({"type": "last-prompt", "leafUuid": "a3", "sessionId": sid}).to_string(),
    ]
    .join("\n")
        + "\n"
}

async fn rig_with_transcript(sid: &str) -> (Rig, std::path::PathBuf) {
    let r = rig().await;
    let path = tt::scratch_dir("rewind-resume").join(format!("{sid}.jsonl"));
    std::fs::write(&path, transcript_of_rig(sid)).unwrap();
    sqlx::query("UPDATE runs SET native_session_id = ?, transcript_path = ? WHERE id = ?")
        .bind(sid)
        .bind(path.to_string_lossy().to_string())
        .bind(&r.run)
        .execute(&r.e.app.db)
        .await
        .unwrap();
    (r, path)
}

fn anchors_in(path: &std::path::Path) -> Vec<String> {
    std::fs::read_to_string(path).unwrap().lines().filter(|l| l.contains("\"rewound\":true")).map(String::from).collect()
}

/// 2026-10-04 ai-cc：倒回之後 `--resume` 接回舊分支。倒回時記下倒回點（SECOND 的 parentUuid＝a1）；重啟的
/// `native_resume_plan`（CLI 已經結束）才補進 transcript，補一次就好；重啟前的檢查（CLI 還開著）不補。
#[tokio::test]
async fn the_next_resume_after_a_rewind_starts_from_the_rewind_point() {
    let sid = "5e551011-0000-4000-8000-000000000001";
    let (r, path) = rig_with_transcript(sid).await;
    let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
    call(&r, &r.ids[2], &tui).await.unwrap();
    let row: (String, Option<String>, i64) =
        sqlx::query_as("SELECT bot_id, leaf_uuid, transcript_len FROM rewind_anchors WHERE session_id = ?").bind(sid).fetch_one(&r.e.app.db).await.unwrap();
    assert_eq!(row, (r.bot.clone(), Some("a1".to_string()), transcript_of_rig(sid).len() as i64));
    assert!(anchors_in(&path).is_empty(), "CLI 還開著：寫了也會被它結束時那行舊 leaf 蓋掉，先不寫");

    std::fs::OpenOptions::new()
        .append(true)
        .open(&path)
        .and_then(|mut f| std::io::Write::write_all(&mut f, format!("{}\n", json!({"type": "last-prompt", "leafUuid": "a3", "sessionId": sid})).as_bytes()))
        .unwrap();
    let bot = db::bot(&r.e.app.db, &r.bot).await.unwrap().unwrap();
    let _ = lifecycle::native_resume_plan(&r.e.app, &bot, crate::config::LOCAL_HOST, true, None).await.unwrap();
    assert!(anchors_in(&path).is_empty(), "重啟前的檢查不寫");
    sqlx::query("UPDATE runs SET state = 'stopped', ended_at = ? WHERE id = ?").bind(db::now()).bind(&r.run).execute(&r.e.app.db).await.unwrap();
    let _ = lifecycle::native_resume_plan(&r.e.app, &bot, crate::config::LOCAL_HOST, false, None).await.unwrap();
    assert_eq!(anchors_in(&path), vec![anchor::line(sid, &Some("a1".into()))]);
    assert!(std::fs::read_to_string(&path).unwrap().ends_with(&format!("{}\n", anchor::line(sid, &Some("a1".into())))), "錨點在檔尾");
    let _ = lifecycle::native_resume_plan(&r.e.app, &bot, crate::config::LOCAL_HOST, false, None).await.unwrap();
    assert_eq!(anchors_in(&path).len(), 1, "補過就不再補");

    std::fs::OpenOptions::new()
        .append(true)
        .open(&path)
        .and_then(|mut f| {
            std::io::Write::write_all(
                &mut f,
                format!("{}\n", json!({"type": "user", "uuid": "u4", "parentUuid": "a1", "message": {"role": "user", "content": "new"}})).as_bytes(),
            )
        })
        .unwrap();
    let _ = lifecycle::native_resume_plan(&r.e.app, &bot, crate::config::LOCAL_HOST, false, None).await.unwrap();
    let left: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM rewind_anchors").fetch_one(&r.e.app.db).await.unwrap();
    assert_eq!(left, 0);
    assert_eq!(anchors_in(&path).len(), 1);
}

/// 第一則也能倒：接回空對話（`leafUuid: null`）。transcript 裡找不到那一則（或 run 沒記 transcript）就不記，倒回照樣成功。
#[tokio::test]
async fn rewinding_the_first_prompt_pins_an_empty_conversation_and_a_missing_prompt_pins_nothing() {
    let sid = "5e551011-0000-4000-8000-000000000002";
    let (r, _path) = rig_with_transcript(sid).await;
    let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
    call(&r, &r.ids[0], &tui).await.unwrap();
    let leaf: Option<Option<String>> = sqlx::query_scalar("SELECT leaf_uuid FROM rewind_anchors WHERE session_id = ?").bind(sid).fetch_optional(&r.e.app.db).await.unwrap();
    assert_eq!(leaf, Some(None));

    let r = rig().await;
    let tui = FakeTui::new(&[A, SECOND, C], Faults::default());
    call(&r, &r.ids[2], &tui).await.unwrap();
    let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM rewind_anchors WHERE bot_id = ?").bind(&r.bot).fetch_one(&r.e.app.db).await.unwrap();
    assert_eq!(n, 0, "沒有 transcript：不記");
}

/// 排隊中被撤掉的那一則從來沒進過 pane：選單上沒有它，不能算進要跳過的同開頭訊息（#1122）。
#[tokio::test]
async fn a_prompt_revoked_from_the_queue_is_not_counted_when_skipping_same_first_lines() {
    let r = rig().await;
    let ids = insert_msgs(&r.e.app, &r.bot, &[("user", "again"), ("assistant", "OK"), ("user", "again")]).await;
    let revoked = turn_for(&r, &ids[2], "failed").await;
    sqlx::query("UPDATE turns SET delivery='failed' WHERE id=?").bind(&revoked).execute(&r.e.app.db).await.unwrap();
    let tui = FakeTui::new(&[A, SECOND, C, "again"], Faults::default());
    let out = call(&r, &ids[0], &tui).await.unwrap();
    assert_eq!(tui.restored(), Some(3), "選單上唯一的那一則 again");
    assert_eq!(out["hidden"], 3);
}

/// 更舊還有一則同句：不能因為多算一則而倒到更早那一則之前（#1122）。
#[tokio::test]
async fn a_revoked_prompt_does_not_push_the_rewind_to_an_older_identical_one() {
    let r = rig().await;
    let ids = insert_msgs(&r.e.app, &r.bot, &[("user", "again"), ("assistant", "OK"), ("user", "again"), ("assistant", "OK"), ("user", "again")]).await;
    let revoked = turn_for(&r, &ids[4], "failed").await;
    sqlx::query("UPDATE turns SET delivery='failed' WHERE id=?").bind(&revoked).execute(&r.e.app.db).await.unwrap();
    let tui = FakeTui::new(&[A, SECOND, C, "again", "again"], Faults::default());
    call(&r, &ids[2], &tui).await.unwrap();
    assert_eq!(tui.restored(), Some(4), "倒的是第二則 again，不是更早那一則");
}
