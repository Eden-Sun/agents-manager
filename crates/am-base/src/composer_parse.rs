//! Terminal screen, composer and prompt suggestion parsing helpers.

use am_ports::CaptureParser;
use anyhow::Result;
use crate::herdr::{HerdrClient, HerdrError, PaneRead};
use std::borrow::Cow;
use std::collections::HashMap;
use std::sync::{Mutex, OnceLock};
use std::time::{Duration, Instant};

pub fn is_box_bottom(row: &str) -> bool {
    let t = row.trim();
    t.starts_with('╰') && t.ends_with('╯')
}

/// The marker glyph a kind's composer row starts with.
fn composer_glyph(kind: &str) -> Option<char> {
    match kind {
        "claude" | "grok" | "muse" => Some('❯'),
        "codex" => Some('›'),
        "agy" => Some('>'),
        _ => None,
    }
}

/// One row of a screen read with `format: ansi`: the visible characters, each with whether it was drawn dim.
pub fn styled_chars(row: &str) -> Vec<(char, bool)> {
    styled_cells(row).into_iter().map(|c| (c.ch, c.dim)).collect()
}

/// One visible cell of a styled row.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Cell {
    pub ch: char,
    pub dim: bool,
    pub fg: bool,
    pub fg_rgb: Option<(u8, u8, u8)>,
    pub bg_rgb: Option<(u8, u8, u8)>,
}

pub fn styled_cells(row: &str) -> Vec<Cell> {
    let mut out = Vec::new();
    let mut dim = false;
    let mut fg = false;
    let mut fg_rgb: Option<(u8, u8, u8)> = None;
    let mut bg_rgb: Option<(u8, u8, u8)> = None;
    let mut it = row.chars().peekable();
    while let Some(c) = it.next() {
        if c != '\u{1b}' {
            if c != '\r' {
                out.push(Cell { ch: c, dim, fg, fg_rgb, bg_rgb });
            }
            continue;
        }
        if it.peek() != Some(&'[') {
            it.next();
            continue;
        }
        it.next();
        let mut params = String::new();
        let mut fin = None;
        for d in it.by_ref() {
            if ('@'..='~').contains(&d) {
                fin = Some(d);
                break;
            }
            params.push(d);
        }
        if fin != Some('m') {
            continue;
        }
        let nums: Vec<&str> = params.split(';').collect();
        let mut i = 0;
        while i < nums.len() {
            match nums[i] {
                "" | "0" => {
                    dim = false;
                    fg = false;
                    fg_rgb = None;
                    bg_rgb = None;
                }
                "2" => dim = true,
                "22" => dim = false,
                "39" => {
                    fg = false;
                    fg_rgb = None;
                }
                "49" => bg_rgb = None,
                n if matches!(n.parse::<u8>(), Ok(30..=37 | 90..=97)) => fg = true,
                "38" | "48" | "58" => {
                    let is_fg = nums[i] == "38";
                    if is_fg {
                        fg = true;
                    }
                    let rgb = match nums.get(i + 1).copied() {
                        Some("2") => {
                            let c = |k: usize| nums.get(i + 2 + k).and_then(|v| v.parse::<u8>().ok());
                            match (c(0), c(1), c(2)) {
                                (Some(r), Some(g), Some(b)) => Some((r, g, b)),
                                _ => None,
                            }
                        }
                        Some("5") => nums.get(i + 2).and_then(|v| v.parse::<u8>().ok()).map(xterm256_rgb),
                        _ => None,
                    };
                    if nums[i] != "58" {
                        if is_fg {
                            fg_rgb = rgb;
                        } else {
                            bg_rgb = rgb;
                        }
                    }
                    i += match nums.get(i + 1).copied() {
                        Some("5") => 2,
                        Some("2") => 4,
                        _ => 0,
                    };
                }
                _ => {}
            }
            i += 1;
        }
    }
    out
}

fn xterm256_rgb(n: u8) -> (u8, u8, u8) {
    match n {
        0..=7 => [(0, 0, 0), (128, 0, 0), (0, 128, 0), (128, 128, 0), (0, 0, 128), (128, 0, 128), (0, 128, 128), (192, 192, 192)][n as usize],
        8..=15 => [(128, 128, 128), (255, 0, 0), (0, 255, 0), (255, 255, 0), (0, 0, 255), (255, 0, 255), (0, 255, 255), (255, 255, 255)][(n - 8) as usize],
        16..=231 => {
            let v = n - 16;
            let step = |x: u8| if x == 0 { 0u8 } else { 55 + 40 * x };
            (step(v / 36), step((v / 6) % 6), step(v % 6))
        }
        _ => {
            let g = 8 + 10 * (n - 232);
            (g, g, g)
        }
    }
}

pub(crate) fn luma((r, g, b): (u8, u8, u8)) -> f32 {
    0.2126 * f32::from(r) + 0.7152 * f32::from(g) + 0.0722 * f32::from(b)
}

pub fn is_hint_cell(cell: &Cell, marker: Option<&Cell>) -> bool {
    if cell.dim {
        return true;
    }
    let (Some(fg), Some(bg)) = (cell.fg_rgb, cell.bg_rgb.or(marker.and_then(|m| m.bg_rgb))) else { return false };
    let Some(marker_fg) = marker.and_then(|m| m.fg_rgb) else { return false };
    let bg_l = luma(bg);
    let marker_contrast = (luma(marker_fg) - bg_l).abs();
    if marker_contrast <= f32::EPSILON {
        return false;
    }
    (luma(fg) - bg_l).abs() / marker_contrast < 0.6
}

fn hint_cell(kind: &str, cell: &Cell, marker: Option<&Cell>) -> bool {
    is_hint_cell(cell, marker) || (kind == "muse" && crate::capture::muse::is_hint_cell(cell, marker))
}

pub fn strip_ansi(row: &str) -> String {
    styled_chars(row).into_iter().map(|(c, _)| c).collect()
}

/// Keep Codex screen parsing inside the main conversation when its workspace panel is open.
/// The 0.171 TUI draws a persistent `│` divider and a `+` control in the workspace header;
/// transcript text in the right pane must not be read as main composer, activity, or status.
pub fn codex_main_conversation(screen: &str) -> Cow<'_, str> {
    let rows: Vec<Vec<(char, usize, usize)>> = screen.lines().map(visible_chars_with_columns).collect();
    let mut divider_counts = HashMap::<usize, usize>::new();
    for row in &rows {
        for &(ch, _, column) in row {
            if ch == '│' && column >= 24 {
                *divider_counts.entry(column).or_default() += 1;
            }
        }
    }
    let Some((&divider, &count)) = divider_counts.iter().max_by_key(|(_, count)| *count) else {
        return Cow::Borrowed(screen);
    };
    if count < 8.max(rows.len() / 4) {
        return Cow::Borrowed(screen);
    }
    let header = rows.iter().take(5).any(|row| {
        row.iter().enumerate().any(|(i, &(ch, _, column))| {
            if ch != '│' || column.abs_diff(divider) > 12 {
                return false;
            }
            row[i + 1..].iter().any(|&(right_ch, _, _)| right_ch == '+')
                && row[i + 1..].iter().any(|&(right_ch, _, _)| !right_ch.is_whitespace())
        })
    });
    if !header {
        return Cow::Borrowed(screen);
    }

    let mut out = String::with_capacity(screen.len());
    for (i, row) in screen.split('\n').enumerate() {
        if i > 0 {
            out.push('\n');
        }
        let cut = visible_chars_with_columns(row)
            .into_iter()
            .filter(|(ch, _, column)| *ch == '│' && column.abs_diff(divider) <= 12)
            .min_by_key(|(_, _, column)| column.abs_diff(divider))
            .map(|(_, byte, _)| byte);
        match cut {
            Some(byte) => out.push_str(&row[..byte]),
            None => out.push_str(row),
        }
    }
    Cow::Owned(out)
}

/// Visible character, byte offset, and terminal column. SGR sequences do not occupy cells;
/// wide Unicode characters do. This lets the divider stay aligned even when the conversation
/// contains CJK text or emoji.
fn visible_chars_with_columns(row: &str) -> Vec<(char, usize, usize)> {
    let mut out = Vec::new();
    let mut byte = 0;
    let mut column = 0;
    while byte < row.len() {
        let rest = &row[byte..];
        let Some(ch) = rest.chars().next() else { break };
        if ch == '\u{1b}' {
            let next = byte + ch.len_utf8();
            if row[next..].starts_with('[') {
                byte = next + 1;
                while byte < row.len() {
                    let control = row[byte..].chars().next().unwrap_or('\0');
                    byte += control.len_utf8();
                    if ('@'..='~').contains(&control) {
                        break;
                    }
                }
            } else {
                byte = next;
                if byte < row.len() {
                    byte += row[byte..].chars().next().unwrap_or('\0').len_utf8();
                }
            }
            continue;
        }
        let width = terminal_cell_width(ch);
        if ch != '\r' {
            out.push((ch, byte, column));
        }
        column += width;
        byte += ch.len_utf8();
    }
    out
}

fn terminal_cell_width(ch: char) -> usize {
    let c = ch as u32;
    if matches!(c, 0x0300..=0x036F | 0x1AB0..=0x1AFF | 0x1DC0..=0x1DFF | 0x20D0..=0x20FF | 0xFE00..=0xFE0F | 0xFE20..=0xFE2F | 0xE0100..=0xE01EF) {
        return 0;
    }
    if matches!(c, 0x1100..=0x115F | 0x2329..=0x232A | 0x2E80..=0xA4CF | 0xAC00..=0xD7A3 | 0xF900..=0xFAFF | 0xFE10..=0xFE19 | 0xFE30..=0xFE6F | 0xFF00..=0xFF60 | 0xFFE0..=0xFFE6 | 0x1F300..=0x1FAFF | 0x20000..=0x3FFFD) {
        2
    } else {
        1
    }
}

pub struct ComposerRow {
    pub idx: usize,
    pub boxed: bool,
    pub after_glyph: Vec<(char, bool)>,
    pub marker: Option<Cell>,
}

pub fn composer_row(kind: &str, lines: &[&str]) -> Option<usize> {
    locate_composer(kind, lines, false, composer_tail(kind, lines)).map(|c| c.idx)
}

pub(crate) const COMPOSER_TAIL: usize = 24;
/// codex 草稿的窗口上限（與 `composer_text_rows` 的 400 列讀取上限一致）。
pub(crate) const CODEX_DRAFT_MAX: usize = 400;

/// codex 底部的狀態列（實機 0.155：`  gpt-… low · <cwd> · Context … used …`；摺疊貼上時是 `  GPT-6.1-Sol default · <cwd>`，
/// 底下還可能有一列警告）。判斷用「· 分隔」或「Context … used」。
fn looks_like_codex_footer(row: &str) -> bool {
    let t = row.trim();
    t.contains(" · ") || (t.contains("Context") && t.contains("% used"))
}

/// 草稿的底邊（不含）：`›` 之後第一列底部狀態列；它前面有一列空白的墊行時，草稿到墊行為止。
/// 沒有狀態列時，退回「非空、又不縮排」的列（助理的輸出 `•` 也是這種列）。草稿內的空白行都保留。
pub(crate) fn codex_boundary(lines: &[&str], composer: usize) -> usize {
    for i in composer + 1..lines.len() {
        let row = strip_ansi(lines[i]);
        if looks_like_codex_footer(&row) {
            let pad = i.checked_sub(1).filter(|&p| p > composer && strip_ansi(lines[p]).trim().is_empty());
            return pad.unwrap_or(i);
        }
        if !row.trim().is_empty() && !row.starts_with("  ") {
            return i;
        }
    }
    lines.len()
}

/// codex 當前 composer 的 `›` 列（由下往上找）。候選的底邊若是助理的輸出（`•`）就是歷史訊息，不是當前 composer，跳過往上找。
pub(crate) fn codex_composer_row(lines: &[&str]) -> Option<usize> {
    let n = lines.len();
    let from = n.saturating_sub(CODEX_DRAFT_MAX);
    (from..n).rev().find(|&idx| {
        if !strip_ansi(lines[idx]).starts_with('›') {
            return false;
        }
        let boundary = codex_boundary(lines, idx);
        !(boundary < n && strip_ansi(lines[boundary]).starts_with('•'))
    })
}

pub fn composer_tail(kind: &str, lines: &[&str]) -> usize {
    if kind == "codex" {
        if let Some(idx) = codex_composer_row(lines) {
            let distance = lines.len() - idx;
            if distance > COMPOSER_TAIL {
                return distance.min(CODEX_DRAFT_MAX);
            }
        }
        return COMPOSER_TAIL;
    }
    if !matches!(kind, "claude" | "muse") || locate_composer(kind, lines, false, COMPOSER_TAIL).is_some() {
        return COMPOSER_TAIL;
    }
    let rule = |i: usize| is_rule_row(strip_ansi(lines[i]).trim());
    let n = lines.len();
    let Some(bottom) = (n.saturating_sub(COMPOSER_TAIL)..n).rev().find(|&i| rule(i)) else { return COMPOSER_TAIL };
    let Some(top) = (0..bottom).rev().find(|&i| rule(i)) else { return COMPOSER_TAIL };
    let marker = top + 1;
    if marker < bottom && strip_ansi(lines[marker]).trim_start().starts_with('❯') {
        (n - marker).max(COMPOSER_TAIL)
    } else {
        COMPOSER_TAIL
    }
}

fn is_particle(c: &Cell) -> bool {
    ('\u{2800}'..='\u{28FF}').contains(&c.ch) && c.fg && !c.dim
}

fn blank_particles(cells: Vec<Cell>, drop: bool) -> Vec<Cell> {
    if !drop {
        return cells;
    }
    cells.into_iter().map(|c| if is_particle(&c) { Cell { ch: ' ', dim: false, fg: false, fg_rgb: None, bg_rgb: None } } else { c }).collect()
}

pub fn blank_codex_particles(screen: &str) -> String {
    let styled = screen.contains("\u{1b}[");
    screen.lines().map(|l| blank_particles(styled_cells(l), styled).into_iter().map(|c| c.ch).collect::<String>()).collect::<Vec<_>>().join("\n")
}

pub(crate) fn locate_composer(kind: &str, lines: &[&str], drop_particles: bool, tail: usize) -> Option<ComposerRow> {
    let glyph = composer_glyph(kind)?;
    let from = lines.len().saturating_sub(tail);
    (from..lines.len()).rev().find_map(|idx| {
        let cells = blank_particles(styled_cells(lines[idx]), drop_particles);
        let mut i = cells.iter().position(|c| !c.ch.is_whitespace())?;
        let boxed = cells[i].ch == '│';
        let mut end = cells.len();
        if boxed {
            i += 1;
            while i < end && cells[i].ch == ' ' {
                i += 1;
            }
            while end > i && cells[end - 1].ch.is_whitespace() {
                end -= 1;
            }
            if end > i && cells[end - 1].ch == '│' {
                end -= 1;
            }
        }
        let marker = cells.get(i).copied();
        (i < end && cells[i].ch == glyph).then(|| ComposerRow {
            idx,
            boxed,
            after_glyph: cells[i + 1..end].iter().map(|c| (c.ch, hint_cell(kind, c, marker.as_ref()))).collect(),
            marker,
        })
    })
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum BoxState {
    Empty,
    NonEmpty,
    Unready,
}

pub fn box_state(kind: &str, screen: &str) -> BoxState {
    let scoped = if kind == "codex" { codex_main_conversation(screen) } else { Cow::Borrowed(screen) };
    let screen = scoped.as_ref();
    let lines: Vec<&str> = screen.lines().collect();
    box_state_within(kind, screen, composer_tail(kind, &lines))
}

pub fn is_agy_placeholder(text: &str) -> bool {
    let t = text.trim();
    t.ends_with("(shift+tab to cycle)") && t.to_ascii_lowercase().contains("mode:")
}

pub fn box_state_within(kind: &str, screen: &str, tail: usize) -> BoxState {
    if kind == "muse" {
        return crate::capture::muse::box_state(screen);
    }
    let scoped = if kind == "codex" { codex_main_conversation(screen) } else { Cow::Borrowed(screen) };
    let screen = scoped.as_ref();
    let lines: Vec<&str> = screen.lines().collect();
    let particles = kind == "codex" && screen.contains("\u{1b}[");
    let Some(c) = locate_composer(kind, &lines, particles, tail) else { return BoxState::Unready };
    if kind == "codex" && codex_composer_row(&lines) != Some(c.idx) {
        return BoxState::Unready;
    }
    if kind == "agy" {
        let has_top_rule = lines[..c.idx].iter().rev().take(6).any(|r| is_rule_row(strip_ansi(r).trim()));
        if !has_top_rule {
            return BoxState::Unready;
        }
    }
    let content = marker_row_content(kind, &c, particles);
    let (skip, has_content) = if content.is_empty() {
        (0, false)
    } else {
        match hint_rows(kind, &c, &content, &lines, particles) {
            Some(n) => (n, false),
            None => (0, true),
        }
    };
    let rest: Vec<String> = lines[c.idx + 1 + skip..]
        .iter()
        .map(|r| blank_particles(styled_cells(r), particles).into_iter().map(|c| c.ch).collect())
        .collect();
    let edge = match (kind, c.boxed) {
        (_, true) => rest.iter().take(tail).position(|r| is_box_bottom(r)),
        ("claude" | "agy", false) => rest.iter().take(tail).position(|r| is_rule_row(r.trim())),
        ("codex", false) => Some(rest.iter().position(|r| r.trim().is_empty() || !r.starts_with("  ")).unwrap_or(rest.len())),
        _ => None,
    };
    match edge {
        Some(0) => if has_content { BoxState::NonEmpty } else { BoxState::Empty },
        Some(_) => BoxState::NonEmpty,
        None => BoxState::Unready,
    }
}

pub(crate) fn marker_row_content(kind: &str, c: &ComposerRow, particles: bool) -> Vec<(char, bool)> {
    let mut content = c.after_glyph.clone();
    if matches!(content.first(), Some((' ' | '\u{a0}', _))) {
        content.remove(0);
    }
    if c.boxed || particles || matches!(kind, "claude" | "agy" | "muse") {
        while matches!(content.last(), Some((ch, _)) if ch.is_whitespace()) {
            content.pop();
        }
    }
    content
}

pub(crate) fn hint_rows(kind: &str, c: &ComposerRow, content: &[(char, bool)], lines: &[&str], particles: bool) -> Option<usize> {
    let text: String = content.iter().map(|(ch, _)| *ch).collect();
    let text_is_placeholder = kind == "agy" && is_agy_placeholder(&text);
    let visible: Vec<bool> = content.iter().filter(|(ch, _)| !ch.is_whitespace()).map(|(_, hint)| *hint).collect();
    if visible.is_empty() || (!visible.iter().all(|hint| *hint) && !text_is_placeholder) {
        return None;
    }
    let more = lines[c.idx + 1..]
        .iter()
        .take_while(|r| {
            let cells = blank_particles(styled_cells(r), particles);
            let row: String = cells.iter().map(|x| x.ch).collect();
            if is_rule_row(&row) || is_box_bottom(&row) {
                return false;
            }
            let shown: Vec<&Cell> = cells.iter().filter(|x| !x.ch.is_whitespace() && x.ch != '│').collect();
            !shown.is_empty() && shown.iter().all(|x| is_hint_cell(x, c.marker.as_ref()))
        })
        .count();
    Some(more)
}

/// 2.1.326 請求失敗（例如模型不存在）後，輸入列是 `❯ ` 接 dim 的這句（實機擷取 `claude-2.1.326-failed-empty-hint.ansi`）。
/// 純文字讀看不到 dim，所以只認 composer 列的內容**完全等於**這句；多一個字就是使用者的草稿。
const CLAUDE_FAILED_REQUEST_HINT: &str = "Once fixed, resend your message";

/// 純文字讀的失敗提示：composer 列內容完全等於 [`CLAUDE_FAILED_REQUEST_HINT`] 時拿掉那句，留下空的 `❯`。
fn plain_failed_request_hint(kind: &str, screen: &str) -> String {
    if kind != "claude" || !screen.contains(CLAUDE_FAILED_REQUEST_HINT) {
        return screen.to_string();
    }
    let lines: Vec<&str> = screen.lines().collect();
    let Some(c) = locate_composer(kind, &lines, false, composer_tail(kind, &lines)) else { return screen.to_string() };
    let content: String = marker_row_content(kind, &c, false).into_iter().map(|(ch, _)| ch).collect();
    if content.trim() != CLAUDE_FAILED_REQUEST_HINT {
        return screen.to_string();
    }
    let mut plain: Vec<String> = lines.iter().map(|l| (*l).to_string()).collect();
    plain[c.idx] = plain[c.idx].replacen(CLAUDE_FAILED_REQUEST_HINT, "", 1).trim_end().to_string();
    plain.join("\n")
}

pub fn plain_without_hints(kind: &str, screen: &str) -> String {
    let scoped = if kind == "codex" { codex_main_conversation(screen) } else { Cow::Borrowed(screen) };
    let screen = scoped.as_ref();
    if !screen.contains('\u{1b}') {
        return plain_failed_request_hint(kind, screen);
    }
    let lines: Vec<&str> = screen.lines().collect();
    let particles = kind == "codex";
    let mut plain: Vec<String> = lines.iter().map(|l| strip_ansi(l)).collect();
    if let Some(c) = locate_composer(kind, &lines, particles, composer_tail(kind, &lines)) {
        let content = marker_row_content(kind, &c, particles);
        if let Some(n) = hint_rows(kind, &c, &content, &lines, particles) {
            let cells = blank_particles(styled_cells(lines[c.idx]), particles);
            let glyph = composer_glyph(kind);
            let at = cells.iter().position(|x| Some(x.ch) == glyph).unwrap_or(0);
            let text: String = content.iter().map(|(ch, _)| *ch).collect();
            let is_ph = kind == "agy" && is_agy_placeholder(&text);
            let row: String = cells
                .iter()
                .enumerate()
                .map(|(i, x)| if i > at && (hint_cell(kind, x, c.marker.as_ref()) || is_ph) { ' ' } else { x.ch })
                .collect();
            plain[c.idx] = if c.boxed { row } else { row.trim_end().to_string() };
            plain.drain(c.idx + 1..c.idx + 1 + n);
        }
    }
    plain.join("\n")
}

pub const SUGGESTION_MAX_CHARS: usize = 500;

pub fn prompt_suggestion(kind: &str, screen: &str) -> Option<String> {
    if kind != "claude" || !screen.contains('\u{1b}') || box_state(kind, screen) != BoxState::Empty {
        return None;
    }
    let lines: Vec<&str> = screen.lines().collect();
    let c = locate_composer(kind, &lines, false, composer_tail(kind, &lines))?;
    let content = marker_row_content(kind, &c, false);
    let more = hint_rows(kind, &c, &content, &lines, false)?;
    let mut text: String = content.iter().map(|(ch, _)| *ch).collect::<String>().trim().to_string();
    for row in &lines[c.idx + 1..c.idx + 1 + more] {
        let cells: String = styled_cells(row).into_iter().map(|x| x.ch).filter(|ch| *ch != '│').collect();
        let part = cells.trim();
        if part.is_empty() {
            continue;
        }
        if text.chars().next_back().is_some_and(|a| a.is_ascii()) && part.chars().next().is_some_and(|b| b.is_ascii()) {
            text.push(' ');
        }
        text.push_str(part);
    }
    (!text.is_empty() && text.chars().count() <= SUGGESTION_MAX_CHARS).then_some(text)
}

/// 框的橫線：只由 `─`／`━` 組成的整行。ASCII 的 `---`、`===`、`___` 是草稿裡的 markdown 分隔線，不是框。
fn is_box_rule(s: &str) -> bool {
    !s.is_empty() && s.chars().all(|c| "─━".contains(c))
}

pub fn is_rule_row(s: &str) -> bool {
    !s.is_empty() && s.chars().all(|c| "─━-=_╭╮╰╯".contains(c))
}

/// Strip grok's right-edge scrollbar `█` and right-aligned `h:mm AM|PM` clock.
pub fn strip_grok_decor(line: &str) -> String {
    let mut s = line.trim_end().trim_end_matches('█').trim_end().to_string();
    if let Some(rest) = s.strip_suffix(" AM").or_else(|| s.strip_suffix(" PM")) {
        if let Some((head, clock)) = rest.rsplit_once(' ') {
            let ok = clock.len() >= 4
                && clock.len() <= 5
                && clock.chars().filter(|c| *c == ':').count() == 1
                && clock.chars().all(|c| c.is_ascii_digit() || c == ':');
            if ok && head.ends_with(' ') {
                s = head.trim_end().to_string();
            }
        }
    }
    s
}

/// Prompt-echo prefix per CLI; single source for `after_last_prompt_echo` / `last_prompt_echo_text`.
pub fn prompt_echo_prefix(kind: &str) -> Option<&'static str> {
    match kind {
        "claude" | "grok" | "muse" => Some("❯ "),
        "codex" => Some("› "),
        "agy" => Some("> "),
        _ => None,
    }
}

/// Empty composer = waiting for input? The bare marker row after stripping box frames (grok's
/// `│ ❯ │` never matches `clean_screen`'s test). Also true while claude works under a spinner, so
/// only meaningful with "nothing changed" (the progress poller's idle net → `try_fallback`).
pub fn pane_awaits_input(kind: &str, text: &str) -> bool {
    if kind == "claude" {
        return crate::capture::claude::PARSER.awaits_input(text);
    }
    if kind == "muse" {
        return crate::capture::muse::awaits_input(text);
    }
    let Some(marker) = prompt_echo_prefix(kind).and_then(|p| p.trim_end().chars().next()) else { return false };
    text.lines().rev().take(12).any(|l| {
        let mut chars = l.chars().filter(|c| !c.is_whitespace() && !"│┃╭╮╰╯─━".contains(*c));
        chars.next() == Some(marker) && chars.next().is_none()
    })
}

pub fn undecorate_row(line: &str) -> String {
    let s = strip_grok_decor(line);
    s.trim().trim_start_matches('│').trim_end_matches('│').trim().to_string()
}

/// 讀回草稿的一列。時鐘裝飾（`… 10:30 PM`）只有 grok 畫；其他 kind 的草稿文字可能正好以時間結尾，不能剪掉。
fn undecorate_for(kind: &str, line: &str) -> String {
    if kind == "grok" {
        return undecorate_row(line);
    }
    line.trim().trim_start_matches('│').trim_end_matches('│').trim().to_string()
}

pub fn composer_text(kind: &str, screen: &str) -> Option<String> {
    composer_text_rows(kind, screen, false, None)
}

pub fn composer_text_whole(kind: &str, screen: &str) -> Option<String> {
    composer_text_rows(kind, screen, matches!(kind, "claude" | "codex"), None)
}

/// Read a known pasted draft using the same bounded window as the delivery state check.
/// Codex continuation rows keep their blank lines; an unindented footer is outside the draft.
pub fn composer_text_whole_within(kind: &str, screen: &str, tail: usize) -> Option<String> {
    composer_text_rows(kind, screen, matches!(kind, "claude" | "codex"), Some(tail))
}

/// 字頭行的字頭在第 0 欄（框的話是框線後第一格）。縮排的字頭是草稿的續行（`  ❯ npm test`），不是輸入列。
fn at_marker_column(raw: &str, marker: &str) -> bool {
    let t = raw.trim_end();
    let body = match t.trim_start().strip_prefix('│') {
        Some(inner) => inner.strip_prefix(' ').unwrap_or(inner),
        None => t,
    };
    body.starts_with(marker)
}

/// 續行的內容。claude／codex 的非框續行先是終端畫的兩欄縮排，之後才是使用者自己打的縮排（程式碼、清單），只去掉前者。
/// 框的續行（grok）與其他 kind 照舊整行 trim（`trimmed`）。
fn continuation_body(kind: &str, raw: &str, trimmed: String) -> String {
    let t = raw.trim_end();
    if !matches!(kind, "claude" | "codex") || t.trim_start().starts_with('│') {
        return trimmed;
    }
    t.strip_prefix("  ").unwrap_or(t.trim_start()).to_string()
}

fn composer_text_rows(kind: &str, screen: &str, keep_blank_rows: bool, tail: Option<usize>) -> Option<String> {
    if kind == "muse" && (crate::capture::muse::box_state(screen) == BoxState::Unready || !crate::capture::muse::first_line_in_view(screen)) {
        return None;
    }
    let plain = plain_without_hints(kind, screen);
    let screen = plain.as_str();
    let marker = prompt_echo_prefix(kind)?.trim_end();
    if pane_awaits_input(kind, screen) {
        return None;
    }
    let lines: Vec<&str> = screen.lines().collect();
    let window = tail.map_or_else(|| composer_tail(kind, &lines), |n| n.max(composer_tail(kind, &lines)).min(400));
    let from = lines.len().saturating_sub(window);
    let tail = &lines[from..];
    let idx = tail.iter().rposition(|l| {
        let t = undecorate_for(kind, l);
        if !(at_marker_column(l, marker) && t.starts_with(marker)) {
            return false;
        }
        let content = t[marker.len()..].trim();
        !content.is_empty() && !(kind == "agy" && is_agy_placeholder(content))
    })?;
    let codex_end = if kind == "codex" {
        if codex_composer_row(&lines) != Some(from + idx) {
            return None;
        }
        Some(codex_boundary(&lines, from + idx))
    } else {
        None
    };
    let mut out: Vec<String> = Vec::new();
    for (n, line) in tail[idx..].iter().enumerate() {
        if codex_end.is_some_and(|end| from + idx + n >= end) {
            break;
        }
        let row = undecorate_for(kind, line);
        let body = if n == 0 { row[marker.len()..].trim().to_string() } else { continuation_body(kind, line, row) };
        if n > 0 && ((body.is_empty() && !keep_blank_rows) || is_box_rule(&body) || is_box_bottom(&body)) {
            break;
        }
        if n > 0 && kind == "muse" && out[0].starts_with('/') {
            break;
        }
        out.push(body);
    }
    let joined = out.join("\n").trim().to_string();
    if joined.is_empty() {
        None
    } else {
        Some(joined)
    }
}

pub fn ansi_unsupported(e: &anyhow::Error) -> bool {
    e.downcast_ref::<HerdrError>().map(|h| h.message.to_ascii_lowercase().contains("format")).unwrap_or(false)
}

pub const PLAIN_FOR_ANSI_WARN_SECS: u64 = 600;
static PLAIN_FOR_ANSI_WARNED: OnceLock<Mutex<HashMap<String, Instant>>> = OnceLock::new();

pub fn should_warn_plain_for_ansi(pane: &str) -> bool {
    let Ok(mut seen) = PLAIN_FOR_ANSI_WARNED.get_or_init(Default::default).lock() else { return false };
    warn_due(&mut seen, pane, Instant::now())
}

pub fn warn_due(seen: &mut HashMap<String, Instant>, pane: &str, now: Instant) -> bool {
    let window = Duration::from_secs(PLAIN_FOR_ANSI_WARN_SECS);
    seen.retain(|_, at| now.duration_since(*at) < window);
    if seen.contains_key(pane) {
        return false;
    }
    seen.insert(pane.to_string(), now);
    true
}

pub async fn read_styled_snapshot(
    client: &HerdrClient,
    pane: &str,
    source: &str,
    lines: u32,
) -> Result<PaneRead> {
    match client.pane_read_ansi(pane, source, lines).await {
        Ok(r) => {
            if r.format != "ansi" && should_warn_plain_for_ansi(pane) {
                tracing::warn!(pane, format = %r.format, "asked herdr for a styled read and got plain text; placeholders will read as busy");
            }
            Ok(r)
        }
        Err(e) if ansi_unsupported(&e) => {
            if should_warn_plain_for_ansi(pane) {
                tracing::warn!(pane, error = %e, "herdr has no styled pane.read; using the plain read");
            }
            Ok(client.pane_read(pane, source, lines).await?)
        }
        Err(e) => Err(e),
    }
}

pub async fn read_styled(client: &HerdrClient, pane: &str, source: &str, lines: u32) -> Result<String> {
    Ok(read_styled_snapshot(client, pane, source, lines).await?.text)
}

#[cfg(test)]
mod composer_draft_shape_tests {
    use super::*;

    #[test]
    fn a_known_codex_multiline_window_keeps_blank_rows_and_excludes_the_footer() {
        let rows: Vec<String> = (0..48).map(|i| if i == 17 { String::new() } else { format!("dispatch {i}") }).collect();
        let mut screen = format!("› {}\n", rows[0]);
        for row in &rows[1..] { screen.push_str(&format!("  {row}\n")); }
        screen.push_str("\ngpt-6.1-sol context 13%\n");
        assert_eq!(composer_text_whole_within("codex", &screen, 72), Some(rows.join("\n")));
        assert_eq!(composer_text_whole_within("codex", &screen, 24), Some(rows.join("\n")));
        assert_eq!(composer_text_whole_within("codex", &screen.replace('›', " "), 72), None);
    }

    /// 合成的 codex 畫面（不是實機截圖）：43 行、中文 markdown 表格、空白行（不縮排的 `""`）、縮排的程式碼、
    /// 倒數第 40 列以上才是 `›`，下方是 footer。歷史的 `›` 與 `•` 回覆在上面，不能被當成當前 composer。
    fn codex_long_draft_screen(msg: &[String], history_above: bool) -> String {
        let mut rows: Vec<String> = Vec::new();
        if history_above {
            rows.push("› 上一則的問題".into());
            rows.push("• 上一則的回覆很長很長".into());
            rows.push("  續行的回覆".into());
            rows.push(String::new());
        }
        for (i, line) in msg.iter().enumerate() {
            rows.push(if i == 0 { format!("› {line}") } else if line.is_empty() { String::new() } else { format!("  {line}") });
        }
        rows.push(String::new());
        rows.push("gpt-6.1-sol · ~/project/agents-manager".into());
        rows.join("\n") + "\n"
    }

    fn long_message() -> Vec<String> {
        let mut m = vec!["請看以下比較表：".to_string(), String::new(), "| 項目 | 說明 | 狀態 |".into(), "|---|---|---|".into()];
        for i in 0..20 {
            m.push(format!("| 第 {i} 項 | 中文說明很長很長很長很長很長很長很長很長 | 完成 |"));
        }
        m.push(String::new());
        m.push("    縮排的程式碼 fn main() {}".into());
        m.push(String::new());
        m.push("最後一段，使用者自己打的。".into());
        m
    }

    #[test]
    fn a_43_row_codex_draft_with_blank_rows_and_a_footer_is_read_back_exactly() {
        let msg = long_message();
        let screen = codex_long_draft_screen(&msg, true);
        let lines: Vec<&str> = screen.lines().collect();
        assert!(composer_tail("codex", &lines) > COMPOSER_TAIL, "窗口要跟著草稿長到底部 footer");
        assert_eq!(composer_text_whole("codex", &screen), Some(msg.join("\n")), "逐字一致（含空白行與縮排）");
        assert_eq!(box_state("codex", &screen), BoxState::NonEmpty);
    }

    #[test]
    fn a_history_prompt_above_assistant_output_is_not_the_composer() {
        let screen = "› 舊問題\n• 舊回覆\n  續行\n".to_string();
        assert_eq!(composer_text_whole("codex", &screen), None);
        assert_eq!(box_state("codex", &screen), BoxState::Unready);
    }

    /// 2.1.281 真畫面形狀（`claude-2.1.281-multiline-draft.ansi`）：`❯` 在第 0 欄、續行縮排兩格、框線是 `─`。
    #[test]
    fn a_continuation_line_that_starts_with_the_glyph_is_draft_text() {
        let screen = "────────\n❯ 請執行\n  ❯ npm test\n  第三段\n────────\n  host | pt | 5h:96%\n";
        assert_eq!(composer_text_whole("claude", screen).as_deref(), Some("請執行\n❯ npm test\n第三段"));
    }

    #[test]
    fn a_draft_line_that_looks_like_a_rule_is_draft_text() {
        let screen = "────────\n❯ 第一段\n  ---\n  第三段\n────────\n  host | pt | 5h:96%\n";
        assert_eq!(composer_text_whole("claude", screen).as_deref(), Some("第一段\n---\n第三段"));
    }

    #[test]
    fn a_continuation_keeps_the_users_own_indentation() {
        let screen = "────────\n❯ 第一段\n      縮排的程式\n────────\n  host | pt | 5h:96%\n";
        assert_eq!(composer_text_whole("claude", screen).as_deref(), Some("第一段\n    縮排的程式"));
    }

    /// 草稿結尾是「兩個空白＋時間 AM／PM」時，不能被當成 grok 的時鐘裝飾剪掉：`strip_grok_decor` 只該給 grok 用。
    #[test]
    fn a_claude_draft_ending_in_a_clock_time_is_read_back_whole() {
        let screen = "────────\n❯ call me at  10:30 PM\n────────\n  host | pt | 5h:96%\n";
        assert_eq!(composer_text_whole("claude", screen).as_deref(), Some("call me at  10:30 PM"));
    }
}

#[cfg(test)]
mod agy_placeholder_tests {
    use super::*;

    const RULE: &str = "────────────────────────────────────────";
    /// agy 1.5.9 真機（tmux 讀出的 ANSI，2026-11-14）：輸入列、上下分隔線與頁尾。
    /// `placeholder` 是 `>` 後面的內容（原樣含 SGR）。
    fn real(placeholder: &str, footer_right: &str) -> String {
        format!(
            "      \u{1b}[38;5;75m▄▀▀▄\u{1b}[39m        Antigravity CLI 1.5.9\n\u{1b}[90m{RULE}\u{1b}[39m\n\u{1b}[94m>\u{1b}[39m{placeholder}\n\u{1b}[90m{RULE}\u{1b}[39m\n\u{1b}[90m? for shortcuts\u{1b}[39m    {footer_right}\n"
        )
    }

    /// herdr 讀同一個畫面時把亮黑（SGR 90）標準化成 `38;5;8`（頁尾與分隔線在真機讀出來就是這個樣子）。
    fn real_herdr(placeholder: &str) -> String {
        format!(
            "      Antigravity CLI 1.5.9\n\u{1b}[0m\u{1b}[38;5;8m{RULE}\u{1b}[0m\n\u{1b}[0m\u{1b}[38;5;12m>\u{1b}[0m{placeholder}\n\u{1b}[0m\u{1b}[38;5;8m{RULE}\u{1b}[0m\n\u{1b}[0m\u{1b}[38;5;8m? for shortcuts\u{1b}[0m\n"
        )
    }

    /// 2026-11-14 m4p：agy child 在非預設模式下啟動，輸入列的佔位字是「Auto mode: …」，被當成草稿回了 409 `composer_busy`。
    #[test]
    fn the_real_mode_placeholders_are_empty_on_a_styled_read() {
        for text in [
            "Auto mode: edits & safe commands auto-approved (shift+tab to cycle)",
            "Accept-edits mode: file edits auto-approved (shift+tab to cycle)",
            "Plan mode: research & plan only (shift+tab to cycle)",
        ] {
            let sgr90 = real(&format!(" \u{1b}[90m{text}\u{1b}[39m"), "\u{1b}[32maccept-edits\u{1b}[39m · Gemini 3.8 Flash · high");
            assert_eq!(box_state("agy", &sgr90), BoxState::Empty, "SGR 90：{text}");
            let herdr = real_herdr(&format!(" \u{1b}[38;5;8m{text}\u{1b}[0m"));
            assert_eq!(box_state("agy", &herdr), BoxState::Empty, "38;5;8：{text}");
        }
    }

    #[test]
    fn the_idle_screen_and_a_typed_prompt_are_unchanged() {
        assert_eq!(box_state("agy", &real("", "Gemini 3.8 Flash · high")), BoxState::Empty);
        assert_eq!(box_state("agy", &real(" hello world", "Gemini 3.8 Flash · high")), BoxState::NonEmpty, "打的字是預設前景色");
        assert_eq!(box_state("agy", &real_herdr(" hello world")), BoxState::NonEmpty);
        assert_eq!(box_state("agy", &real(" x", "\u{1b}[32maccept-edits\u{1b}[39m · Gemini 3.8 Flash · high")), BoxState::NonEmpty);
    }

    /// 灰字只放過佔位字：打的字旁邊還有灰字（混著）仍然是有字；其他 kind 的灰字不受影響。
    #[test]
    fn typed_text_next_to_gray_text_still_counts_and_other_kinds_are_unchanged() {
        let mixed = real(" typed \u{1b}[90mgray\u{1b}[39m", "");
        assert_eq!(box_state("agy", &mixed), BoxState::NonEmpty);
        let claude = format!("\u{1b}[90m{RULE}\u{1b}[39m\n❯ \u{1b}[90mAuto mode text\u{1b}[39m\n\u{1b}[90m{RULE}\u{1b}[39m\n");
        assert_eq!(box_state("claude", &claude), BoxState::NonEmpty, "claude 的灰字不當提示（它的提示是 dim）");
    }

    /// 使用者或 daemon 打進 claude 輸入框的正常文字，即使含 try／retry／/help 也是有字（d143c2bc3 回歸）。
    #[test]
    fn claude_typed_text_containing_hint_words_is_not_an_empty_box() {
        for text in ["please try again", "看 /help", "retry later"] {
            let screen = format!("{RULE}\n❯ {text}\n{RULE}\n");
            assert_eq!(box_state("claude", &screen), BoxState::NonEmpty, "{text}");
        }
    }

    #[test]
    fn plain_without_hints_drops_the_agy_placeholder_row_text() {
        let s = real(" \u{1b}[90mAuto mode: edits & safe commands auto-approved (shift+tab to cycle)\u{1b}[39m", "");
        let plain = plain_without_hints("agy", &s);
        assert!(!plain.contains("Auto mode"), "{plain}");
        assert!(plain.contains(">"), "{plain}");
    }

    /// agy 1.5.8：自訂 status line 被暫時覆蓋為狀態訊息（Copied…、設定錯誤通知）時，輸入框狀態不受干擾（issue #2114）。
    #[test]
    fn agy_status_messages_in_footer_do_not_affect_box_state() {
        for msg in [
            "Copied 3 lines (42 characters)",
            "Failed to save settings: permission denied",
            "Permission rules reloaded from settings.json",
        ] {
            assert_eq!(box_state("agy", &real("", msg)), BoxState::Empty, "空框＋狀態訊息：{msg}");
            assert_eq!(box_state("agy", &real(" user prompt", msg)), BoxState::NonEmpty, "有字＋狀態訊息：{msg}");
        }
    }

    /// agy 1.5.16 合成樣本（依 issue #2196 描述合成）：輸入框上方是步驟清單與分階段計時，游標列 `> 2. …` 在框線之上。
    /// 輸入框本身仍是空的（只有 `>`），步驟列不能被當成草稿，也不能讓 `pane_awaits_input` 失準。
    #[test]
    fn step_list_above_the_composer_does_not_change_the_box() {
        let steps = format!(
            "  ✓ 1. Read the spec\n> 2. Run the tests\n  3. [ ] Update docs\n⋮ 1 more\nRunning command... 18s\n{RULE}\n>\n{RULE}\n? for shortcuts    Gemini 3.8 Flash · high\n"
        );
        assert_eq!(box_state("agy", &steps), BoxState::Empty);
        assert_eq!(composer_text("agy", &steps), None);
        assert!(pane_awaits_input("agy", &steps));
        let typed = steps.replace(&format!("\n>\n{RULE}"), &format!("\n> 接著做\n{RULE}"));
        assert_eq!(box_state("agy", &typed), BoxState::NonEmpty);
        assert_eq!(composer_text("agy", &typed).as_deref(), Some("接著做"));
    }
}
