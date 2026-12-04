//! agy 的對話倒回（#2274，SPEC §6.13）：只倒對話，**不動檔案**。
//!
//! **絕不使用 `/rewind`**：agy 的 `/rewind` 會直接還原使用者的檔案，沒有確認頁。這裡只用輸入列空著時的兩下 Esc：
//! 第一下頁尾出現 `press esc again to rewind`，第二下開 `Rewind Conversation (chat only)` 選單
//! （`Workspace and artifact files are left untouched.`）。標題不是 `(chat only)`、或沒有那一行，就 Esc 退出，絕不按 Enter。
//!
//! 按 Enter 之前：選單是 chat-only、游標那則就是目標（去掉 `...` 後是目標全文的前綴；沒截斷就要整段相同）。
//! 選單上的則數必須等於紀錄裡（未倒回、真的送達）符合的則數，不等就 Esc 退出。按 Enter 後輸入列的字要等於目標才算成功。
//!
//! 畫面樣本：`agy_1.5.23_rewind_*.txt`（實機 agy 1.5.23，Linux，預設 inline 畫面）。

use std::time::{Duration, Instant};

use super::{keys, Done, Fail, Pane, MENU_WAIT_MS, POLL_MS, RESTORE_WAIT_MS, STEP_WAIT_MS, TYPE_SETTLE_MS};
use crate::composer_parse::plain_without_hints;

const KIND: &str = "agy";
pub const TITLE: &str = "Rewind Conversation";
pub const CHAT_ONLY: &str = "(chat only)";
pub const UNTOUCHED: &str = "Workspace and artifact files are left untouched.";
const FOOTER: &str = "Keyboard:";
/// 第一下 Esc 之後頁尾的提示：再按一下才開選單。
pub const HINT: &str = "press esc again to rewind";
/// 往上最多移幾格：超過就當找不到。
const MAX_STEPS: usize = 400;
/// 清輸入列：每個邏輯行大約兩下 ctrl+u（實機 2026-12-03：60 行約 120 下），上限依目標行數算，再多留一點。
const CLEAR_KEYS_PER_LINE: usize = 3;
const CLEAR_KEYS_SLACK: usize = 6;

/// 讀畫面（去樣式），跟 claude 的 [`super::read`] 一樣，只是判讀用 agy 的規則。
pub async fn read(pane: &dyn Pane) -> Result<String, Fail> {
    pane.read().await.map(|raw| plain_without_hints(KIND, &raw)).map_err(|e| Fail::Pane(e.to_string()))
}

fn is_rule(line: &str) -> bool {
    let t = line.trim();
    t.chars().count() >= 8 && t.chars().all(|c| c == '─')
}

/// 輸入列看得到的文字與是不是只顯示了一部分。長的多行文字會被截成一段（上面一列 `↑ N more lines`），
/// 那時看得到的字是目標的連續一段，不是全文（實機 2026-12-03：60 行的訊息只看得到最後約 20 行）。
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Composer {
    pub text: String,
    pub windowed: bool,
    /// 輸入列的邏輯行數（含看不見的，從 `↑ N more lines` 算出來）。
    pub lines: usize,
}

fn more_lines(row: &str) -> Option<usize> {
    let t = row.trim();
    if !(t.starts_with('↑') || t.starts_with('↓')) || !(t.ends_with("more lines") || t.ends_with("more line")) {
        return None;
    }
    t.split_whitespace().find_map(|w| w.parse::<usize>().ok())
}

/// 輸入列：最下面一個方框（兩條 `─` 之間）。第一列是 `> `、續列縮排兩格；`↑ N more lines` 不算字。空的＝`None`。
/// 不用 `composer_text_whole`：那個會抓到上面對話紀錄裡的 `> ` 列。
pub fn composer(screen: &str) -> Option<Composer> {
    let lines: Vec<&str> = screen.lines().collect();
    let rules: Vec<usize> = lines.iter().enumerate().filter(|(_, l)| is_rule(l)).map(|(i, _)| i).collect();
    let n = rules.len();
    if n < 2 {
        return None;
    }
    let (top, bottom) = (rules[n - 2], rules[n - 1]);
    let rows = &lines[top + 1..bottom];
    let first = rows.first()?;
    let head = first.strip_prefix("> ").or_else(|| (first.trim_end() == ">").then_some(""))?;
    let mut out = vec![head.trim_end().to_string()];
    for r in &rows[1..] {
        out.push(r.strip_prefix("  ").unwrap_or(r.trim_start()).trim_end().to_string());
    }
    let hidden: usize = out.iter().filter_map(|r| more_lines(r)).sum();
    let windowed = out.iter().any(|r| more_lines(r).is_some());
    let visible: Vec<&String> = out.iter().filter(|r| more_lines(r).is_none()).collect();
    let text = visible.iter().map(|r| r.as_str()).collect::<Vec<_>>().join("\n").trim().to_string();
    let lines = visible.len() + hidden;
    (!text.is_empty()).then_some(Composer { text, windowed, lines })
}

pub fn composer_text(screen: &str) -> Option<String> {
    composer(screen).map(|c| c.text)
}

/// 游標的位置：一則訊息，或最下面的 `(current)`。
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Cursor {
    Entry(usize),
    Current,
}

/// 選單的樣子。`entries` 是看得到的則數（由舊到新，各是第一列內文）；`block` 用來判斷游標有沒有真的移動。
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Menu {
    pub chat_only: bool,
    pub entries: Vec<String>,
    pub cursor: Cursor,
    pub block: String,
}

fn body(line: &str) -> &str {
    line.trim()
}

/// 最後一個選單標題（標題行，之後到 `Keyboard:` 頁尾之間的列）。沒有頁尾就不是選單。
fn menu_region(screen: &str) -> Option<(usize, Vec<&str>)> {
    let lines: Vec<&str> = screen.lines().collect();
    let title = lines.iter().rposition(|l| body(l).starts_with(TITLE))?;
    let footer = title + 1 + lines[title + 1..].iter().position(|l| body(l).starts_with(FOOTER))?;
    Some((title, lines[title + 1..footer].to_vec()))
}

/// 選單開著（不論是哪一種，就算讀不全）：退出時用這個判斷還要不要按 Esc。
pub fn ui_open(screen: &str) -> bool {
    menu_region(screen).is_some()
}

/// 內文那一列之後縮排的 `(7m ago) · 1 file changed +1 -1`／`(just now)`：不是一則。
fn is_meta(b: &str) -> bool {
    b.starts_with('(') && (b.contains(" ago)") || b.starts_with("(just now)"))
}

/// 選單的判讀。沒有游標（`> `）看得到就回 `None`。
pub fn parse_menu(screen: &str) -> Option<Menu> {
    let (title, region) = menu_region(screen)?;
    let lines: Vec<&str> = screen.lines().collect();
    let title_text = body(lines[title]);
    let chat_only = title_text.contains(CHAT_ONLY) && region.iter().any(|l| body(l) == UNTOUCHED);
    let mut entries: Vec<String> = Vec::new();
    let mut cursor = None;
    for line in &region {
        let is_cursor = line.starts_with("> ");
        let rest = if is_cursor { &line[2..] } else { *line };
        let b = rest.trim();
        if b.is_empty() || b == UNTOUCHED || (b.starts_with('[') && b.ends_with(']')) || is_meta(b) {
            continue;
        }
        if b == "(current)" {
            if is_cursor {
                cursor = Some(Cursor::Current);
            }
            continue;
        }
        if is_cursor {
            cursor = Some(Cursor::Entry(entries.len()));
        }
        entries.push(b.to_string());
    }
    let block = region.iter().map(|l| body(l)).filter(|b| !is_meta(b)).collect::<Vec<_>>().join("\n");
    Some(Menu { chat_only, entries, cursor: cursor?, block })
}

/// 游標那一則的顯示文字（在 `(current)` 上＝`None`）。
pub fn cursor_text(menu: &Menu) -> Option<&str> {
    match menu.cursor {
        Cursor::Entry(i) => menu.entries.get(i).map(String::as_str),
        Cursor::Current => None,
    }
}

/// 比對用：拿掉所有空白（換行當空白、折行不算）與圖片佔位，同 [`super::squash`]。
fn squash(s: &str) -> String {
    super::squash(s)
}

/// 選單上的一則是不是目標：顯示的文字尾巴是 `...`（被截）就只比前綴；沒有截斷就要整段相同。換行已經是空白，整段比。
pub fn entry_matches(display: &str, target: &str) -> bool {
    if let Some((text, header, paths)) = super::attachment_tail(target) {
        return attachment_entry_matches(display, text, header, paths);
    }
    let want = squash(target);
    if want.is_empty() {
        return false;
    }
    let shown = display.trim();
    match shown.strip_suffix("...") {
        Some(head) => {
            let head = squash(head);
            !head.is_empty() && want.starts_with(&head)
        }
        None => squash(shown) == want,
    }
}

/// 附圖訊息的選單列拆開：完整的列回傳（正文之後提示標題之後看得到的字），被截（`...`）的列只看得到的前綴要對得上正文、提示標題的一部分，路徑看不到就回傳空字串。
fn attachment_row(display: &str, text: &str, header: &str) -> Option<(bool, String)> {
    let shown = display.trim();
    let (shown, cut) = match shown.strip_suffix("...") {
        Some(head) => (head, true),
        None => (shown, false),
    };
    let shown = squash(shown);
    let want = squash(text);
    let head = squash(header);
    if !cut {
        let (body, tail) = shown.rsplit_once(&head)?;
        return (body == want).then(|| (true, tail.to_string()));
    }
    let rest = shown.strip_prefix(&want)?;
    (!rest.is_empty() && head.starts_with(rest)).then(|| (false, String::new()))
}

/// 附圖訊息的選單列：正文相同，路徑看得到就必須相同；路徑看不到（列被截、或只有提示標題）就只看正文，同正文的則數由呼叫端數。
/// 正文是空的（只有提示）就只認路徑看得到且相同的。
fn attachment_entry_matches(display: &str, text: &str, header: &str, paths: &str) -> bool {
    if squash(text).is_empty() {
        let shown = squash(display.trim());
        return shown.rsplit_once(&squash(header)).is_some_and(|(body, tail)| body.is_empty() && !tail.is_empty() && tail == squash(paths));
    }
    match attachment_row(display, text, header) {
        Some((true, tail)) => tail.is_empty() || tail == squash(paths),
        Some((false, _)) => true,
        None => false,
    }
}

/// 數「同一句」用的比對：不看附件，正文相同就算（附件不同的也算）；沒有提示標題的完整列要整段相同。
/// 與 [`sent_matches`] 是同一套規則，daemon 的紀錄數與選單數才會對得上。
pub fn body_hit(display: &str, target: &str) -> bool {
    let Some((text, header, _)) = super::attachment_tail(target) else { return entry_matches(display, target) };
    if squash(text).is_empty() {
        return entry_matches(display, target);
    }
    if attachment_row(display, text, header).is_some() {
        return true;
    }
    let shown = display.trim();
    !shown.ends_with("...") && squash(shown) == squash(text)
}

/// 紀錄裡一則送出的字（`prompt_text`，沒有就是內容）是不是目標那句；與 [`body_hit`] 同一套規則。
pub fn sent_matches(delivered: &str, target: &str) -> bool {
    match super::attachment_tail(target) {
        Some((text, _, _)) if !squash(text).is_empty() => squash(body_of(delivered)) == squash(text),
        _ => !squash(target).is_empty() && squash(delivered) == squash(target),
    }
}

/// 目標的正文（去掉附件提示與路徑）；沒有附件就是原文。
pub fn body_of(target: &str) -> &str {
    super::attachment_tail(target).map_or(target, |(text, _, _)| text)
}

/// 整段相同（跳過較新的同文字訊息用；agy 會把各行接起來，不能只比第一行）。
pub fn same_whole(a: &str, b: &str) -> bool {
    let a = squash(a);
    !a.is_empty() && a == squash(b)
}

fn is_refill_of(text: &str, target: &str) -> bool {
    !squash(text).is_empty() && squash(target).contains(&squash(text))
}

/// 按 Enter 後輸入列裡的字，算不算這一則的倒回：整段相同；或只看得到一部分時，看得到的字是目標的連續一段。
pub fn refill_matches(c: &Composer, target: &str) -> bool {
    if c.windowed {
        is_refill_of(&c.text, target)
    } else {
        squash(&c.text) == squash(target)
    }
}

/// 在 `ms` 內輪詢畫面直到 `f` 給出答案（agy 的讀法）。
async fn wait_agy<T>(pane: &dyn Pane, ms: u64, mut f: impl FnMut(&str) -> Option<T>) -> Result<Option<T>, Fail> {
    let deadline = Instant::now() + Duration::from_millis(ms);
    loop {
        let s = read(pane).await?;
        if let Some(v) = f(&s) {
            return Ok(Some(v));
        }
        if Instant::now() >= deadline {
            return Ok(None);
        }
        tokio::time::sleep(Duration::from_millis(POLL_MS)).await;
    }
}

/// 退出選單：Esc 到畫面離開選單為止。只按 Esc，絕不按 Enter。
async fn step(pane: &dyn Pane, menu: &Menu, key: &str) -> Result<Option<Menu>, Fail> {
    keys(pane, &[key]).await?;
    let prev = menu.block.clone();
    wait_agy(pane, STEP_WAIT_MS, |s| parse_menu(s).filter(|m| m.chat_only && m.block != prev)).await
}

async fn back_out(pane: &dyn Pane) {
    for _ in 0..3 {
        match read(pane).await {
            Ok(s) if !ui_open(&s) => return,
            Err(_) => return,
            _ => {}
        }
        let _ = keys(pane, &["Escape"]).await;
        if let Ok(Some(())) = wait_agy(pane, MENU_WAIT_MS, |s| (!ui_open(s)).then_some(())).await {
            return;
        }
    }
    tracing::warn!("rewind(agy): the rewind menu would not close after three Esc");
}

enum Probe {
    Open,
    Hint,
}

/// 兩下 Esc 開選單：畫面尚未顯示 `HINT` 時，同一次 RPC 連送兩下 `Escape`，避免遠端主機在兩下之間
/// 插入一次 `pane_read` 往返而超過 agy 的雙擊 Esc 時間窗；若畫面已有殘留 `HINT`，則先按一下，
/// 避免把剛打開的選單關掉，未開出時再補連送兩下。
#[cfg(test)]
async fn open_menu(pane: &dyn Pane) -> Result<Menu, Fail> {
    let has_hint = read(pane).await?.contains(HINT);
    open_menu_with_hint(pane, has_hint).await
}

async fn open_menu_with_hint(pane: &dyn Pane, has_hint: bool) -> Result<Menu, Fail> {
    let opened = if has_hint {
        keys(pane, &["Escape"]).await?;
        let first = wait_agy(pane, MENU_WAIT_MS, |s| {
            if ui_open(s) {
                Some(Probe::Open)
            } else if s.contains(HINT) {
                Some(Probe::Hint)
            } else {
                None
            }
        })
        .await?;
        match first {
            Some(Probe::Open) => true,
            Some(Probe::Hint) => {
                keys(pane, &["Escape"]).await?;
                if wait_agy(pane, MENU_WAIT_MS, |s| ui_open(s).then_some(())).await?.is_some() {
                    true
                } else {
                    keys(pane, &["Escape", "Escape"]).await?;
                    wait_agy(pane, MENU_WAIT_MS, |s| ui_open(s).then_some(())).await?.is_some()
                }
            }
            None => false,
        }
    } else {
        keys(pane, &["Escape", "Escape"]).await?;
        wait_agy(pane, MENU_WAIT_MS, |s| ui_open(s).then_some(())).await?.is_some()
    };
    if !opened {
        return Err(Fail::MenuNotShown);
    }
    let s = read(pane).await?;
    match parse_menu(&s) {
        Some(m) if m.chat_only => Ok(m),
        _ => {
            back_out(pane).await;
            Err(Fail::MenuNotShown)
        }
    }
}

/// 驅動 agy 的倒回到 `target` 之前。`skip`：從新到舊，整段相同的較新訊息有幾則要跳過。`expected`：紀錄裡（未倒回、真的送達）
/// 整段相同的則數（含目標本身）；選單上的則數必須等於它。呼叫端持 bot 鎖、已確認閒著、輸入列空著之前會先檢查。
pub async fn drive(pane: &dyn Pane, target: &str, skip: usize, expected: usize) -> Result<Done, Fail> {
    let s = read(pane).await?;
    if ui_open(&s) {
        return Err(Fail::UiBusy);
    }
    if composer_text(&s).is_some() {
        return Err(Fail::ComposerBusy);
    }
    let mut menu = open_menu_with_hint(pane, s.contains(HINT)).await?;

    if expected == 1 && super::attachment_tail(target).is_none() {
        let mut found = false;
        for _ in 0..MAX_STEPS {
            if cursor_text(&menu).is_some_and(|d| entry_matches(d, target)) {
                found = true;
                break;
            }
            match step(pane, &menu, "Up").await? {
                Some(next) => menu = next,
                None => break,
            }
        }
        if !found {
            back_out(pane).await;
            return Err(Fail::NotInMenu);
        }
        if matches!(menu.cursor, Cursor::Entry(0)) {
            match step(pane, &menu, "Up").await? {
                None => {
                    back_out(pane).await;
                    return Err(Fail::FirstMessage);
                }
                Some(above) => {
                    if step(pane, &above, "Down").await?.is_none() {
                        back_out(pane).await;
                        return Err(Fail::NotInMenu);
                    }
                }
            }
        }
    } else {
        let mut steps = 0usize;
        let mut seen = 0usize;
        let mut found_at = None;
        let mut reached_top = false;
        for _ in 0..MAX_STEPS {
            let Some(next) = step(pane, &menu, "Up").await? else {
                reached_top = true;
                break;
            };
            steps += 1;
            menu = next;
            if cursor_text(&menu).is_some_and(|d| body_hit(d, target)) {
                if seen == skip && found_at.is_none() {
                    found_at = Some(steps);
                }
                seen += 1;
            }
        }
        if !reached_top {
            back_out(pane).await;
            return Err(Fail::NotInMenu);
        }
        if seen != expected {
            tracing::warn!(menu = seen, record = expected, "rewind(agy): the menu and the record disagree on how many times this text was said");
            back_out(pane).await;
            return Err(Fail::NotInMenu);
        }
        let Some(found) = found_at else {
            back_out(pane).await;
            return Err(Fail::NotInMenu);
        };
        if found == steps {
            back_out(pane).await;
            return Err(Fail::FirstMessage);
        }
        for _ in found..steps {
            let Some(next) = step(pane, &menu, "Down").await? else {
                back_out(pane).await;
                return Err(Fail::NotInMenu);
            };
            menu = next;
        }
    }

    let s = read(pane).await?;
    let Some(now) = parse_menu(&s).filter(|m| m.chat_only) else {
        back_out(pane).await;
        return Err(Fail::NotInMenu);
    };
    let shown = cursor_text(&now).map(str::to_string);
    if !shown.as_deref().is_some_and(|d| entry_matches(d, target)) {
        back_out(pane).await;
        return Err(Fail::TextMismatch(shown.unwrap_or_default()));
    }

    keys(pane, &["Enter"]).await?;
    let refill = wait_agy(pane, RESTORE_WAIT_MS, |s| (!ui_open(s)).then(|| composer(s))).await?;
    let Some(Some(view)) = refill else {
        return Err(Fail::Unconfirmed);
    };
    if !refill_matches(&view, target) {
        return Err(Fail::Unconfirmed);
    }
    Ok(Done { pane_cleared: clear_refill(pane, view.text, target).await? })
}

/// 倒回後輸入列裡的原文交給網頁；輸入列要空著。只清 CLI 放回來的那段（整段是目標的一部分才清）。
async fn clear_refill(pane: &dyn Pane, text: String, target: &str) -> Result<bool, Fail> {
    if is_refill_of(&text, target) {
        clear_all(pane, target.lines().count().max(1)).await
    } else {
        tracing::warn!(composer_chars = text.chars().count(), "rewind(agy): the composer holds something other than the rewound prompt; leaving it");
        Ok(false)
    }
}

/// 用 ctrl+u 清輸入列：按一下讀一次，直到空；上限依邏輯行數算。**絕不送 ctrl+c**（agy 的 ctrl+c 會顯示退出提示）。
/// `lines`：要清的文字有幾個邏輯行（折行不算：一下 ctrl+u 就清掉一整行）。
pub async fn clear_all(pane: &dyn Pane, lines: usize) -> Result<bool, Fail> {
    let cap = CLEAR_KEYS_PER_LINE * lines.max(1) + CLEAR_KEYS_SLACK;
    for _ in 0..cap {
        let s = read(pane).await?;
        if ui_open(&s) {
            return Ok(false);
        }
        if composer_text(&s).is_none() {
            return Ok(true);
        }
        keys(pane, &["ctrl+u"]).await?;
        tokio::time::sleep(Duration::from_millis(POLL_MS)).await;
    }
    let s = read(pane).await?;
    Ok(!ui_open(&s) && composer_text(&s).is_none())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::{Arc, Mutex as StdMutex};

    const CHAT_ONLY_MENU: &str = include_str!("agy_1.5.23_rewind_chat_only_menu.txt");
    const CHAT_ONLY_SHORT: &str = include_str!("agy_1.5.23_rewind_chat_only_60x16.txt");
    const CHAT_ONLY_CHERRY: &str = include_str!("agy_1.5.23_rewind_chat_only_cherry.txt");
    const DONE_MULTILINE: &str = include_str!("agy_1.5.23_rewind_done_multiline_composer.txt");
    const HINT_ONLY: &str = include_str!("agy_1.5.23_rewind_hint_after_one_esc.txt");
    const DANGEROUS: &str = include_str!("agy_1.5.23_slash_rewind_DANGEROUS_restores_files.txt");

    const LONG: &str = "create a file a.txt containing ONE, then reply only: done1這是一則很長的中文訊息，用來看選單在超過寬度時怎麼截斷：一二三四五六七八九十一二三四五六七八九十一二三四五六七八\n九十一二三四五六七八九十一二三四五六七八九十結尾。只回\nok3";

    fn plain(raw: &str) -> String {
        plain_without_hints(KIND, raw)
    }

    #[test]
    fn chat_only_menu_parses_entries_and_the_current_cursor() {
        let s = plain(CHAT_ONLY_MENU);
        assert!(ui_open(&s));
        let m = parse_menu(&s).expect("menu");
        assert!(m.chat_only);
        assert_eq!(m.cursor, Cursor::Current);
        assert_eq!(m.entries.len(), 3, "{:?}", m.entries);
        assert!(m.entries[1].starts_with("first line X second line Y"), "{:?}", m.entries);
    }

    #[test]
    fn a_short_screen_still_shows_the_cursor_entry() {
        let m = parse_menu(&plain(CHAT_ONLY_SHORT)).expect("menu");
        assert!(m.chat_only);
        assert_eq!(m.cursor, Cursor::Entry(0));
        assert_eq!(cursor_text(&m), Some("create a file a.txt containing ONE, then reply only: done1"));
    }

    #[test]
    fn a_truncated_entry_matches_only_the_full_text_it_starts() {
        let m = parse_menu(&plain(CHAT_ONLY_CHERRY)).expect("menu");
        let shown = m.entries.iter().find(|e| e.ends_with("...")).expect("truncated entry");
        assert!(entry_matches(shown, LONG));
        assert!(!entry_matches(shown, "create a file a.txt containing TWO"));
        assert!(!entry_matches("first line X second line Y, reply only ok4", "first line X second line Y, reply only ok5"), "沒截斷就要整段相同");
        assert!(entry_matches("first line X second line Y, reply only ok4", "first line X\nsecond line Y, reply only ok4"), "換行當空白");
    }

    #[test]
    fn the_dangerous_slash_rewind_menu_is_open_but_not_chat_only() {
        let s = plain(DANGEROUS);
        assert!(ui_open(&s));
        let m = parse_menu(&s).expect("menu");
        assert!(!m.chat_only, "/rewind 的選單不是 chat only，絕不能按 Enter");
    }

    #[test]
    fn the_hint_is_not_a_menu_and_the_composer_is_empty() {
        let s = plain(HINT_ONLY);
        assert!(!ui_open(&s));
        assert!(s.contains(HINT));
        assert_eq!(composer_text(&s), None);
    }

    #[test]
    fn a_restored_multiline_composer_reads_back_whole() {
        let s = plain(DONE_MULTILINE);
        assert!(!ui_open(&s));
        let text = composer_text(&s).expect("composer");
        assert_eq!(squash(&text), squash("first line X\nsecond line Y, reply only ok4"));
    }

    #[tokio::test]
    async fn a_time_that_moves_on_its_own_is_not_a_step() {
        let a = FakeAgy::new(&["one", "two"], "");
        a.key("Escape");
        a.key("Escape");
        let pane: &dyn Pane = &a;
        let first = parse_menu(&pane.read().await.unwrap()).expect("menu");
        let second = parse_menu(&pane.read().await.unwrap()).expect("menu");
        assert_eq!(first.cursor, second.cursor);
        assert_eq!(first.block, second.block, "只有 (Nm ago) 變了，不算游標動");
    }

    #[tokio::test]
    async fn a_single_expected_match_with_visible_older_entry_skips_extra_up_down() {
        let a = FakeAgy::new(&["one", "two", "three"], "");
        let pane: &dyn Pane = &a;
        let done = drive(pane, "two", 0, 1).await.expect("rewind to two");
        assert!(done.pane_cleared);
        let ups = a.log().iter().filter(|k| *k == "Up").count();
        let downs = a.log().iter().filter(|k| *k == "Down").count();
        assert_eq!((ups, downs), (2, 0), "畫面上已有較舊的 one，不需多按 Up/Down 試探：{:?}", a.log());
        assert_eq!(a.composer(), "");
    }

    #[tokio::test]
    async fn a_single_expected_first_message_is_refused_without_enter() {
        let a = FakeAgy::new(&["one", "two"], "");
        let pane: &dyn Pane = &a;
        assert!(matches!(drive(pane, "one", 0, 1).await, Err(Fail::FirstMessage)));
        assert!(!a.log().iter().any(|k| k == "Enter"));
    }

    #[tokio::test]
    async fn a_sixty_line_refill_needs_a_cap_that_counts_its_lines() {
        let text: String = (1..=60).map(|i| format!("row {i}")).collect::<Vec<_>>().join("\n");
        let a = FakeAgy::new(&[], &text);
        let pane: &dyn Pane = &a;
        assert!(!clear_all(pane, 1).await.unwrap(), "一行的上限清不掉六十行");
        let b = FakeAgy::new(&[], &text);
        let pane: &dyn Pane = &b;
        assert!(clear_all(pane, 60).await.unwrap());
        assert_eq!(b.composer(), "");
    }

    #[test]
    fn a_single_hidden_line_is_a_window_as_well() {
        let c = composer("────────────────────\n> ↑ 1 more lines\n  row 2\n  row 3\n────────────────────\n").expect("composer");
        assert!(c.windowed);
        assert_eq!(c.lines, 3);
        let c = composer("────────────────────\n> ↑ 1 more line\n  row 2\n  row 3\n────────────────────\n").expect("composer");
        assert!(c.windowed, "單數的標記也是捲動");
        assert_eq!(c.lines, 3);
        assert_eq!(c.text, "row 2\nrow 3");
    }

    #[test]
    fn a_windowed_composer_reports_its_hidden_lines_and_matches_a_contiguous_part() {
        let target: String = (1..=60).map(|i| format!("row {i}")).collect::<Vec<_>>().join("\n");
        let screen = "────────────────────\n> ↑ 58 more lines\n  row 59\n  row 60\n────────────────────\n";
        let c = composer(screen).expect("composer");
        assert!(c.windowed);
        assert_eq!(c.lines, 60);
        assert_eq!(c.text, "row 59\nrow 60");
        assert!(refill_matches(&c, &target));
        assert!(!refill_matches(&c, "row 1"), "看得到的不是目標的連續一段");
        let whole = composer("────────────────────\n> row 1\n  row 2\n────────────────────\n").expect("composer");
        assert!(!whole.windowed);
        assert!(refill_matches(&whole, "row 1\nrow 2"));
        assert!(!refill_matches(&whole, "row 1"), "沒截斷就要整段相同");
    }

    const ATT_TEXT: &str = "Look at the attached image, then reply only: done4";
    const ATT_HEADER: &str = "附加圖片（請讀取這個檔案來查看）：";
    const ATT_PATH: &str = "/home/u/scratch/proof.png";
    const TEXT_PLAIN_CUT: &str = "Look at the attached image, then reply only: done4 and more...";

    fn delivered_attachment() -> String {
        format!("{ATT_TEXT}\n\n{ATT_HEADER}\n{ATT_PATH}")
    }

    #[test]
    fn a_menu_row_with_the_header_but_no_path_matches_its_body_only() {
        let row = format!("{ATT_TEXT}  {ATT_HEADER}");
        assert!(entry_matches(&row, &delivered_attachment()));
        assert!(body_hit(&row, &delivered_attachment()));
        assert!(!entry_matches(&format!("{ATT_TEXT} more  {ATT_HEADER}"), &delivered_attachment()), "正文不同不算");
    }

    #[test]
    fn a_truncated_menu_row_matches_when_its_visible_part_agrees_with_the_body_and_header() {
        let cut_in_header = format!("{ATT_TEXT}  附加圖片（請讀取...");
        assert!(entry_matches(&cut_in_header, &delivered_attachment()));
        assert!(body_hit(&cut_in_header, &delivered_attachment()));
        assert!(!entry_matches(&format!("{ATT_TEXT} x  附加圖片（請讀取..."), &delivered_attachment()), "正文不同不算");
        assert!(!entry_matches("Look at the attached im...", &delivered_attachment()), "正文沒看全，驗不了");
        assert!(!body_hit(TEXT_PLAIN_CUT, &delivered_attachment()), "純文字被截的列不是附圖那則");
    }

    #[test]
    fn a_menu_row_that_shows_a_path_must_show_the_same_one() {
        assert!(entry_matches(&format!("{ATT_TEXT}  {ATT_HEADER} {ATT_PATH}"), &delivered_attachment()));
        let other = format!("{ATT_TEXT}  {ATT_HEADER} /home/u/scratch/other.png");
        assert!(!entry_matches(&other, &delivered_attachment()));
        assert!(body_hit(&other, &delivered_attachment()), "同正文不同附件：數得到，但不是這一則");
    }

    #[test]
    fn a_header_only_target_is_accepted_only_with_the_same_path() {
        let only = format!("{ATT_HEADER}\n{ATT_PATH}");
        assert!(entry_matches(&format!("{ATT_HEADER} {ATT_PATH}"), &only));
        assert!(!entry_matches(ATT_HEADER, &only), "沒有正文也沒有路徑：拒絕");
        assert!(!body_hit(ATT_HEADER, &only));
    }

    #[test]
    fn a_plain_message_with_the_same_body_is_counted_but_is_not_the_attachment() {
        assert!(body_hit(ATT_TEXT, &delivered_attachment()));
        assert!(!entry_matches(ATT_TEXT, &delivered_attachment()));
        assert!(sent_matches(ATT_TEXT, &delivered_attachment()));
        assert!(sent_matches(&delivered_attachment(), &delivered_attachment()));
        assert!(!sent_matches(&delivered_attachment(), ATT_TEXT), "附件訊息不算成純文字的那句");
        assert!(entry_matches(ATT_TEXT, ATT_TEXT));
    }

    #[test]
    fn the_real_attachment_fixtures_match_the_driver_rules() {
        let m = parse_menu(include_str!("agy_1.5.23_rewind_attachment_menu.txt")).expect("選單 fixture 解得出來");
        let row = cursor_text(&m).expect("游標在附圖那則");
        assert!(entry_matches(row, &delivered_attachment()), "真機列：{row:?}");
        assert!(body_hit(row, &delivered_attachment()));
        let c = composer(include_str!("agy_1.5.23_rewind_attachment_composer.txt")).expect("輸入框 fixture");
        let path = c.text.lines().last().expect("路徑那行").to_string();
        assert_eq!(c.text, format!("{ATT_TEXT}\n\n{ATT_HEADER}\n{path}"), "真機：Enter 後輸入框是整段原文（正文＋提示＋路徑）");
        assert!(refill_matches(&c, &format!("{ATT_TEXT}\n\n{ATT_HEADER}\n{path}")));
    }

    #[test]
    fn same_whole_compares_every_line_not_just_the_first() {
        assert!(same_whole("a\nb", "a b"));
        assert!(!same_whole("a\nb", "a\nc"));
        assert!(!same_whole("", ""));
    }


    use super::super::agy_fake::FakeAgy;

    fn agy(entries: &[&str]) -> Arc<FakeAgy> {
        FakeAgy::new(entries, "")
    }

    fn pressed_enter(a: &FakeAgy) -> bool {
        a.log().iter().any(|k| k == "Enter")
    }

    #[tokio::test]
    async fn rewinds_to_the_middle_and_clears_the_refill_with_ctrl_u() {
        let a = agy(&["one", "two", "three"]);
        let pane: &dyn Pane = &a;
        let done = drive(pane, "two", 0, 1).await.expect("rewind");
        assert!(done.pane_cleared);
        assert_eq!(a.entries(), vec!["one".to_string()]);
        assert_eq!(a.composer(), "");
        assert!(!a.log().iter().any(|k| k == "ctrl+c"), "絕不送 ctrl+c");
        assert!(!a.log().iter().any(|k| k.contains("rewind")), "絕不送 /rewind");
    }

    #[tokio::test]
    async fn the_dangerous_menu_is_refused_and_enter_is_never_pressed() {
        let a = FakeAgy::new_with(&["one", "two"], "", true);
        let pane: &dyn Pane = &a;
        assert_eq!(drive(pane, "two", 0, 1).await.unwrap_err(), Fail::MenuNotShown);
        assert!(!pressed_enter(&a), "/rewind 的選單絕不按 Enter");
        assert_eq!(a.entries().len(), 2, "什麼都沒倒");
    }

    #[tokio::test]
    async fn the_first_message_is_refused_with_a_new_reason() {
        let a = agy(&["one", "two"]);
        let pane: &dyn Pane = &a;
        assert_eq!(drive(pane, "one", 0, 1).await.unwrap_err(), Fail::FirstMessage);
        assert!(!pressed_enter(&a));
        assert_eq!(a.entries().len(), 2);
    }

    #[tokio::test]
    async fn a_count_mismatch_between_menu_and_record_refuses() {
        let a = agy(&["same", "x", "same"]);
        let pane: &dyn Pane = &a;
        assert_eq!(drive(pane, "same", 0, 3).await.unwrap_err(), Fail::NotInMenu);
        assert!(!pressed_enter(&a));
    }

    #[tokio::test]
    async fn duplicates_pick_the_one_at_the_right_depth() {
        let a = agy(&["same", "x", "same"]);
        let pane: &dyn Pane = &a;
        assert!(drive(pane, "same", 0, 2).await.is_ok());
        assert_eq!(a.entries(), vec!["same".to_string(), "x".to_string()], "最新的那則被倒掉");
        let b = agy(&["same", "x", "same", "y"]);
        let pane: &dyn Pane = &b;
        assert_eq!(drive(pane, "same", 1, 2).await.unwrap_err(), Fail::FirstMessage, "skip=1 的目標是最舊的那則＝第一則");
    }

    #[tokio::test]
    async fn a_missing_target_is_not_in_menu_and_nothing_is_pressed_but_escape() {
        let a = agy(&["one", "two"]);
        let pane: &dyn Pane = &a;
        assert_eq!(drive(pane, "never sent", 0, 1).await.unwrap_err(), Fail::NotInMenu);
        assert!(!pressed_enter(&a));
        assert!(a.log().iter().all(|k| k == "Escape" || k == "Up" || k == "Down"));
    }

    #[tokio::test]
    async fn a_busy_composer_or_open_menu_is_left_alone() {
        let a = FakeAgy::new(&["one", "two"], "typing");
        let pane: &dyn Pane = &a;
        assert_eq!(drive(pane, "two", 0, 1).await.unwrap_err(), Fail::ComposerBusy);
        assert!(a.log().is_empty());
        let b = agy(&["one", "two"]);
        *b.menu.lock().unwrap() = Some(1);
        let pane: &dyn Pane = &b;
        assert_eq!(drive(pane, "two", 0, 1).await.unwrap_err(), Fail::UiBusy);
        assert!(b.log().is_empty());
    }

    #[tokio::test]
    async fn the_hint_left_over_from_an_earlier_press_opens_the_menu_on_the_first_escape() {
        let a = agy(&["one", "two"]);
        *a.hint.lock().unwrap() = true;
        let pane: &dyn Pane = &a;
        let done = drive(pane, "two", 0, 1).await.expect("rewind");
        assert!(done.pane_cleared);
        assert_eq!(a.log().iter().filter(|k| *k == "Escape").count(), 1, "只按一下");
    }

    #[tokio::test]
    async fn opening_without_hint_sends_double_escape_in_one_batch_so_remote_latency_cannot_expire_it() {
        struct ExpiringHintPane {
            inner: Arc<FakeAgy>,
            batches: std::sync::Mutex<Vec<Vec<String>>>,
        }
        impl Pane for ExpiringHintPane {
            #[cfg(any(test, feature = "test-hooks"))]
            fn race_key(&self) -> String {
                String::new()
            }
            fn read(&self) -> super::super::BoxFuture<'_, anyhow::Result<String>> {
                *self.inner.hint.lock().unwrap() = false;
                self.inner.read()
            }
            fn send_text<'a>(&'a self, text: &'a str) -> super::super::BoxFuture<'a, anyhow::Result<()>> {
                self.inner.send_text(text)
            }
            fn send_keys<'a>(&'a self, keys: &'a [&'a str]) -> super::super::BoxFuture<'a, anyhow::Result<()>> {
                self.batches.lock().unwrap().push(keys.iter().map(|s| (*s).to_string()).collect());
                self.inner.send_keys(keys)
            }
        }
        let pane = ExpiringHintPane { inner: agy(&["one", "two"]), batches: std::sync::Mutex::new(Vec::new()) };
        let done = drive(&pane, "two", 0, 1).await.expect("remote double-Escape in one batch opens menu");
        assert!(done.pane_cleared);
        assert_eq!(pane.batches.lock().unwrap().first().map(Vec::as_slice), Some(&["Escape".to_string(), "Escape".to_string()][..]));
    }

    #[tokio::test]
    async fn a_multiline_refill_is_cleared_line_by_line() {
        let a = FakeAgy::new(&["one", "first\nsecond"], "");
        let pane: &dyn Pane = &a;
        assert!(drive(pane, "first\nsecond", 0, 1).await.expect("rewind").pane_cleared);
        assert_eq!(a.composer(), "");
        assert_eq!(a.log().iter().filter(|k| *k == "ctrl+u").count(), 2, "兩行，每行一下");
    }

    #[tokio::test]
    async fn clear_all_clears_one_line_with_one_ctrl_u_and_never_ctrl_c() {
        let a = FakeAgy::new(&[], "stuck");
        let pane: &dyn Pane = &a;
        assert!(clear_all(pane, 1).await.unwrap());
        assert_eq!(a.composer(), "");
        assert_eq!(a.log(), vec!["ctrl+u".to_string()]);
    }


    const TMUX_SOCK: &str = "am-agy-rewind-e2e";

    fn tmux(args: &[&str]) -> String {
        let out = std::process::Command::new("tmux").arg("-L").arg(TMUX_SOCK).args(args).output().expect("tmux");
        String::from_utf8_lossy(&out.stdout).to_string()
    }

    /// 把 tmux 的 pane 當成 herdr 的 pane：讀＝帶樣式的可見畫面，按鍵＝send-keys。
    struct TmuxPane {
        target: String,
    }

    impl Pane for TmuxPane {
        fn read(&self) -> futures::future::BoxFuture<'_, anyhow::Result<String>> {
            let target = self.target.clone();
            Box::pin(async move { Ok(tmux(&["capture-pane", "-p", "-e", "-t", &target])) })
        }
        fn send_text<'a>(&'a self, text: &'a str) -> futures::future::BoxFuture<'a, anyhow::Result<()>> {
            Box::pin(async move {
                tmux(&["send-keys", "-l", "-t", &self.target, text]);
                Ok(())
            })
        }
        fn send_keys<'a>(&'a self, keys: &'a [&'a str]) -> futures::future::BoxFuture<'a, anyhow::Result<()>> {
            Box::pin(async move {
                for k in keys {
                    let name = match *k {
                        "ctrl+u" => "C-u",
                        other => other,
                    };
                    assert_ne!(name, "C-c", "agy 倒回絕不送 ctrl+c");
                    tmux(&["send-keys", "-t", &self.target, name]);
                }
                Ok(())
            })
        }
        #[cfg(any(test, feature = "test-hooks"))]
        fn race_key(&self) -> String {
            self.target.clone()
        }
    }

    /// 找 agy 的對話檔：內容含這個 nonce 的 `transcript.jsonl`（對話 id 就是目錄名）。
    fn transcript_for(nonce: &str) -> Option<std::path::PathBuf> {
        let home = std::env::var("HOME").ok()?;
        let brain = std::path::Path::new(&home).join(".gemini/antigravity-cli/brain");
        std::fs::read_dir(brain).ok()?.flatten().find_map(|d| {
            let p = d.path().join(".system_generated/logs/transcript.jsonl");
            std::fs::read_to_string(&p).ok().filter(|t| t.contains(nonce)).map(|_| p)
        })
    }

    /// 等 agy 把這一問答完：對話檔的最後一問是 `prompt`（含 nonce）、最後一段回覆是 `reply`。
    async fn wait_reply(pane: &dyn Pane, nonce: &str, prompt_part: &str, reply: &str, budget_secs: u64) -> std::path::PathBuf {
        let deadline = Instant::now() + Duration::from_secs(budget_secs);
        loop {
            let screen = read(pane).await.unwrap_or_default();
            if screen.contains("1. Yes, allow") || screen.to_lowercase().contains("trust") {
                let _ = keys(pane, &["Enter"]).await;
            }
            if let Some(p) = transcript_for(nonce) {
                let text = std::fs::read_to_string(&p).unwrap_or_default();
                let ex = crate::agy_support::last_exchange(&text);
                if ex.user.as_deref().is_some_and(|u| u.contains(prompt_part)) && ex.assistant.as_deref() == Some(reply) {
                    return p;
                }
            }
            assert!(Instant::now() < deadline, "agy 沒有在 {budget_secs}s 內回 {reply:?}；最後畫面：\n{screen}");
            tokio::time::sleep(Duration::from_secs(2)).await;
        }
    }

    /// 等最後一問含 `nonce`、回覆以 `reply_prefix` 開頭的對話檔（倒回後新的一問可能在另一個對話檔裡，所以每個對話檔都看）。
    async fn wait_last_with_nonce(pane: &dyn Pane, nonce: &str, reply_prefix: &str, budget_secs: u64) -> std::path::PathBuf {
        let deadline = Instant::now() + Duration::from_secs(budget_secs);
        loop {
            let screen = read(pane).await.unwrap_or_default();
            if screen.contains("1. Yes, allow") || screen.to_lowercase().contains("trust") {
                let _ = keys(pane, &["Enter"]).await;
            }
            let home = std::env::var("HOME").unwrap_or_default();
            let brain = std::path::Path::new(&home).join(".gemini/antigravity-cli/brain");
            for d in std::fs::read_dir(brain).into_iter().flatten().flatten() {
                let p = d.path().join(".system_generated/logs/transcript.jsonl");
                let Ok(text) = std::fs::read_to_string(&p) else { continue };
                let ex = crate::agy_support::last_exchange(&text);
                if ex.user.as_deref().is_some_and(|u| u.contains(nonce)) && ex.assistant.as_deref().is_some_and(|a| a.starts_with(reply_prefix)) {
                    return p;
                }
            }
            assert!(Instant::now() < deadline, "agy 沒有在 {budget_secs}s 內回 {reply_prefix:?}；最後畫面：\n{screen}");
            tokio::time::sleep(Duration::from_secs(2)).await;
        }
    }

    fn start_agy(dir: &std::path::Path, conversation: Option<&str>) {
        let home = std::env::var("HOME").unwrap_or_default();
        let bin = std::path::Path::new(&home).join(".local/bin/agy");
        let mut cmd = format!("cd {} && {} --dangerously-skip-permissions", dir.display(), bin.display());
        if let Some(c) = conversation {
            cmd.push_str(&format!(" --conversation={c}"));
        }
        tmux(&["kill-session", "-t", "e2e"]);
        tmux(&["new-session", "-d", "-s", "e2e", "-x", "120", "-y", "40", &cmd]);
        tmux(&["set-option", "-t", "e2e", "remain-on-exit", "on"]);
    }

    const PROOF_PNG: [u8; 70] = [137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 13, 73, 72, 68, 82, 0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0, 31, 21, 196, 137, 0, 0, 0, 13, 73, 68, 65, 84, 120, 218, 99, 100, 96, 248, 95, 15, 0, 2, 135, 1, 128, 235, 71, 186, 146, 0, 0, 0, 0, 73, 69, 78, 68, 174, 66, 96, 130];

    /// 附圖的送法同 daemon：`attach::deliver_text`，用 bracketed paste 貼進 agy（多行不會被當成逐行 Enter）。
    fn send_attachment_prompt(dir: &std::path::Path, nonce: &str) -> (String, String) {
        let png = dir.join("proof.png");
        std::fs::write(&png, PROOF_PNG).unwrap();
        let items = [crate::attach::Attachment { id: "att".into(), name: "proof.png".into(), mime: "image/png".into(), size: 70, path: png.to_string_lossy().to_string() }];
        let text = "Look at the attached image, then reply only: done4".to_string();
        let delivered = crate::attach::deliver_text(&text, &items);
        paste_and_send(dir, &delivered);
        (delivered, text)
    }

    fn paste_and_send(dir: &std::path::Path, text: &str) {
        let f = dir.join("paste.txt");
        std::fs::write(&f, text).unwrap();
        tmux(&["load-buffer", &f.to_string_lossy()]);
        tmux(&["paste-buffer", "-p", "-t", "e2e"]);
        std::thread::sleep(Duration::from_millis(800));
        tmux(&["send-keys", "-t", "e2e", "Enter"]);
    }

    #[tokio::test(flavor = "multi_thread")]
    #[ignore = "真機：cargo test -p am-base rewind::agy::tests::agy_real_attachment_menu_and_composer -- --ignored --exact --nocapture（要裝了 agy 並登入、tmux）"]
    async fn agy_real_attachment_menu_and_composer() {
        let nonce = format!("attmeasure{}", std::process::id());
        let dir = crate::test_dirs::scratch_dir(&format!("agy-rewind-attachment-{nonce}"));
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(dir.join("seed.txt"), "seed\n").unwrap();
        let pane = TmuxPane { target: "e2e".into() };

        start_agy(&dir, None);
        tokio::time::sleep(Duration::from_secs(6)).await;
        tmux(&["send-keys", "-t", "e2e", "Enter"]);
        tokio::time::sleep(Duration::from_secs(4)).await;
        let (delivered, _) = send_attachment_prompt(&dir, &nonce);
        wait_last_with_nonce(&pane, &nonce, "done4", 240).await;

        let mut menu = open_menu(&pane).await.expect("chat-only 選單");
        let up = step(&pane, &menu, "Up").await.expect("Up").expect("游標上移一則");
        menu = up;
        let menu_screen = read(&pane).await.unwrap();
        std::fs::write(dir.join("menu-fixture.txt"), &menu_screen).unwrap();
        println!("MENU SCREEN:\n{menu_screen}");
        println!("cursor entry: {:?}", cursor_text(&menu));
        assert!(cursor_text(&menu).is_some_and(|d| entry_matches(d, &delivered)), "選單上的那則要對得上");

        keys(&pane, &["Enter"]).await.unwrap();
        tokio::time::sleep(Duration::from_secs(4)).await;
        let refill_screen = read(&pane).await.unwrap();
        std::fs::write(dir.join("composer-fixture.txt"), &refill_screen).unwrap();
        println!("COMPOSER SCREEN AFTER ENTER:\n{refill_screen}");
        println!("composer_text: {:?}", composer_text(&refill_screen));
        println!("refill_matches: {:?}", composer(&refill_screen).map(|c| refill_matches(&c, &delivered)));

        let lines = delivered.lines().count();
        let cleared = clear_all(&pane, lines).await.expect("clear");
        let after = read(&pane).await.unwrap();
        println!("clear_all={cleared} composer_after_clear={:?}", composer_text(&after));
        std::fs::write(dir.join("composer-after-clear.txt"), &after).unwrap();
        assert!(composer_text(&after).is_none(), "清完輸入框還有東西（圖片或路徑仍掛著）：{:?}", composer_text(&after));

        let again = format!("Reply only: done6 ({nonce})");
        paste_and_send(&dir, &again);
        let transcript = wait_last_with_nonce(&pane, &nonce, "done6", 240).await;
        let ex = crate::agy_support::last_exchange(&std::fs::read_to_string(&transcript).unwrap());
        println!("sent after clear: {:?}", ex.user);
        assert!(ex.user.as_deref().is_some_and(|u| !u.contains("proof.png") && !u.contains("附加")), "清掉後送純文字，舊圖不能跟著送出：{:?}", ex.user);
    }

    #[tokio::test(flavor = "multi_thread")]
    #[ignore = "真機：cargo test -p am-base rewind::agy::tests::agy_real_attachment_drive -- --ignored --exact --nocapture（要裝了 agy 並登入、tmux）"]
    async fn agy_real_attachment_drive() {
        let nonce = format!("attdrive{}", std::process::id());
        let dir = crate::test_dirs::scratch_dir(&format!("agy-rewind-attachment-drive-{nonce}"));
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(dir.join("seed.txt"), "seed\n").unwrap();
        let pane = TmuxPane { target: "e2e".into() };

        start_agy(&dir, None);
        tokio::time::sleep(Duration::from_secs(6)).await;
        tmux(&["send-keys", "-t", "e2e", "Enter"]);
        tokio::time::sleep(Duration::from_secs(4)).await;
        paste_and_send(&dir, &format!("Reply only: done3 ({nonce})"));
        wait_last_with_nonce(&pane, &nonce, "done3", 240).await;
        let (delivered, _) = send_attachment_prompt(&dir, &nonce);
        wait_last_with_nonce(&pane, &nonce, "done4", 240).await;
        let plain = format!("Reply only: done5 ({nonce})");
        paste_and_send(&dir, &plain);
        wait_last_with_nonce(&pane, &nonce, "done5", 240).await;

        let result = drive(&pane, &delivered, 0, 1).await;
        println!("drive result: {result:?}");
        let done = result.expect("倒回到附圖那則");
        assert!(done.pane_cleared, "輸入列要清乾淨");
        assert!(composer_text(&read(&pane).await.unwrap()).is_none(), "輸入列要空著");

        let again = format!("Reply only: done7 ({nonce})");
        paste_and_send(&dir, &again);
        let transcript = wait_last_with_nonce(&pane, &nonce, "done7", 240).await;
        let ex = crate::agy_support::last_exchange(&std::fs::read_to_string(&transcript).unwrap());
        assert!(ex.user.as_deref().is_some_and(|u| !u.contains("proof.png") && !u.contains("附加")), "{:?}", ex.user);
    }

    #[tokio::test(flavor = "multi_thread")]
    #[ignore = "真機：cargo test -p am-base rewind::agy::tests::agy_real_rewind_end_to_end -- --ignored --exact --nocapture（要裝了 agy 並登入、tmux）"]
    async fn agy_real_rewind_end_to_end() {
        let nonce = format!("nonce{}", std::process::id());
        let dir = crate::test_dirs::scratch_dir("agy-rewind-e2e");
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(dir.join("seed.txt"), "seed\n").unwrap();
        let m1 = format!("create a file a.txt containing ONE, then reply only: done1 ({nonce})");
        let m2 = format!("append a line TWO to a.txt, then reply only: done2 ({nonce})");
        let pane = TmuxPane { target: "e2e".into() };

        start_agy(&dir, None);
        tokio::time::sleep(Duration::from_secs(6)).await;
        tmux(&["send-keys", "-t", "e2e", "Enter"]);
        tokio::time::sleep(Duration::from_secs(4)).await;
        tmux(&["send-keys", "-l", "-t", "e2e", &m1]);
        tmux(&["send-keys", "-t", "e2e", "Enter"]);
        let transcript = wait_reply(&pane, &nonce, "create a file a.txt", "done1", 240).await;
        let id = transcript.parent().and_then(|p| p.parent()).and_then(|p| p.parent()).and_then(|p| p.file_name()).unwrap().to_string_lossy().to_string();
        println!("conversation id {id}");

        tmux(&["send-keys", "-l", "-t", "e2e", &m2]);
        tmux(&["send-keys", "-t", "e2e", "Enter"]);
        wait_reply(&pane, &nonce, "append a line TWO", "done2", 240).await;
        assert!(std::fs::read_to_string(dir.join("a.txt")).unwrap().contains("TWO"));

        let menu = open_menu(&pane).await.expect("chat-only 選單");
        assert_eq!(menu.cursor, Cursor::Current, "開選單時游標在 (current)");
        assert!(menu.entries.len() >= 2, "{:?}", menu.entries);
        back_out(&pane).await;

        let result = drive(&pane, &m2, 0, 1).await;
        println!("drive result: {result:?}");
        let done = result.expect("倒回到 M2");
        assert!(done.pane_cleared, "輸入列要清乾淨");
        assert!(std::fs::read_to_string(dir.join("a.txt")).unwrap().contains("TWO"), "只倒對話，檔案不能被還原");
        assert!(composer_text(&read(&pane).await.unwrap()).is_none(), "輸入列要空著");

        start_agy(&dir, Some(&id));
        tokio::time::sleep(Duration::from_secs(8)).await;
        tmux(&["send-keys", "-t", "e2e", "Enter"]);
        tokio::time::sleep(Duration::from_secs(4)).await;
        let menu = open_menu(&pane).await.expect("接回後的選單");
        println!("entries after resume: {:?}", menu.entries);
        assert_eq!(menu.entries.len(), 1, "接回後只剩 M1");
        back_out(&pane).await;

        tmux(&["send-keys", "-l", "-t", "e2e", &m2]);
        tmux(&["send-keys", "-t", "e2e", "Enter"]);
        let transcript = wait_reply(&pane, &nonce, "append a line TWO", "done2", 240).await;
        let text = std::fs::read_to_string(&transcript).unwrap();
        let steps: Vec<String> = text
            .lines()
            .filter(|l| crate::agy_support::user_text(l).is_some())
            .map(|l| serde_json::from_str::<serde_json::Value>(l).ok().and_then(|v| v.get("step_index").map(ToString::to_string)).unwrap_or_default())
            .collect();
        println!("USER_INPUT step_index sequence: {steps:?}");
        tmux(&["kill-session", "-t", "e2e"]);
    }
}
