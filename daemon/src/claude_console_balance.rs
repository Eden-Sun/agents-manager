//! Console Billing 頁的實際餘額（使用者 2026-11-04 核准）。
//!
//! Anthropic 沒有查預付餘額的 API，真正的餘額只在 Console Billing 頁。這裡定期用 agent-browser 帶使用者匯出的登入態
//! （`[claude_api] console_state_file`，agent-browser `state save` 格式，**是憑證**）讀那一頁的文字，解析出
//! purchased／promotional 餘額與每筆促銷的剩餘、總額、到期日，放在記憶體裡給 `GET /api/claude-api/balance` 的 `console` 物件。
//!
//! 規矩：
//! - 固定 session `agm-console-balance`，讀完（含失敗路徑）一定 `close`；整個過程有總逾時，用 tokio 子行程，不擋 runtime。
//! - 純解析（[`parse_console_billing`]）不碰 IO，中英文介面、未登入頁、格式變了都有單元測試。

use std::future::Future;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::io;
use std::time::{Duration, SystemTime};

use chrono::{Datelike, NaiveDate, Utc};
use serde::Serialize;
use serde_json::{json, Value};
use tokio::time::Instant;
use tokio_util::sync::CancellationToken;

use crate::state::App;

pub const SESSION: &str = "agm-console-balance";
const BILLING_URL: &str = "https://platform.claude.com/settings/billing";
const TOTAL_BUDGET: Duration = Duration::from_secs(60);
const STALE_AGE: Duration = Duration::from_secs(600);
const CLOSE_BUDGET: Duration = Duration::from_secs(15);
const CLEANUP_BUDGET: Duration = Duration::from_secs(10);
const POLL_EVERY: Duration = Duration::from_secs(3);
const MAX_POLLS: usize = 8;
/// agent-browser 0.x `close` 之後幾秒內，同 session 的下一個指令會因 socket 已刪、背景 daemon 還在收而失敗
/// （`Failed to connect: No such file or directory`），所以預先 close 後要等一下。
const POST_CLOSE_WAIT: Duration = Duration::from_secs(3);
const OPEN_RETRY_EVERY: Duration = Duration::from_secs(2);
const OPEN_RETRIES: usize = 2;

/// 一筆促銷額度。
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct Promotion {
    pub remaining_usd: f64,
    pub total_usd: f64,
    /// `YYYY-MM-DD`；解析不到日期就是 `None`。
    pub expires_on: Option<String>,
}

#[derive(Debug, Clone, PartialEq)]
pub struct ConsoleBalanceData {
    pub purchased_usd: f64,
    pub promotional_usd: f64,
    pub promotions: Vec<Promotion>,
}

impl ConsoleBalanceData {
    pub fn total_usd(&self) -> f64 {
        self.purchased_usd + self.promotional_usd
    }
}

#[derive(Debug, Clone, PartialEq)]
pub enum ParseOutcome {
    Ok(ConsoleBalanceData),
    /// 頁面是登入畫面。
    LoggedOut,
    /// 不是登入畫面、也找不到餘額（頁面格式變了／還沒載完）。
    ParseFailed,
}

/// `$1,234.56` → 1234.56；整段字串必須剛好是一個金額。
fn parse_money(s: &str) -> Option<f64> {
    let t = s.trim().strip_prefix("US").unwrap_or(s.trim());
    let t = t.strip_prefix('$')?;
    parse_amount_digits(t)
}

fn parse_amount_digits(t: &str) -> Option<f64> {
    let t = t.trim();
    if t.is_empty() || !t.chars().all(|c| c.is_ascii_digit() || c == ',' || c == '.') || !t.starts_with(|c: char| c.is_ascii_digit()) {
        return None;
    }
    t.replace(',', "").parse::<f64>().ok().filter(|v| v.is_finite())
}

/// 一行裡所有 `$金額`（依出現順序）。
fn money_tokens(line: &str) -> Vec<f64> {
    let b = line.as_bytes();
    let mut out = Vec::new();
    let mut i = 0;
    while i < b.len() {
        if b[i] == b'$' {
            let mut j = i + 1;
            while j < b.len() && (b[j].is_ascii_digit() || b[j] == b',' || b[j] == b'.') {
                j += 1;
            }
            if let Some(v) = parse_amount_digits(&line[i + 1..j].trim_end_matches([',', '.'])) {
                out.push(v);
            }
            i = j.max(i + 1);
        } else {
            i += 1;
        }
    }
    out
}

/// 把一行裡的 `$金額` 拿掉，剩下的字（去空白、小寫）；用來判斷「$A of $B」這種只剩連接詞的行。
fn residual_without_money(line: &str) -> String {
    let b = line.as_bytes();
    let mut out = String::new();
    let mut i = 0;
    while i < b.len() {
        if b[i] == b'$' {
            let mut j = i + 1;
            while j < b.len() && (b[j].is_ascii_digit() || b[j] == b',' || b[j] == b'.') {
                j += 1;
            }
            i = j;
        } else {
            let ch = line[i..].chars().next().unwrap();
            if !ch.is_whitespace() {
                out.extend(ch.to_lowercase());
            }
            i += ch.len_utf8();
        }
    }
    out
}

fn is_balance_label(line: &str) -> bool {
    let l = line.trim().to_lowercase();
    if l.contains("credit balance") {
        return true;
    }
    ["額度餘額", "信用餘額", "點數餘額", "额度余额", "信用余额", "点数余额"].iter().any(|k| l.contains(k)) || l == "餘額" || l == "余额"
}

fn is_promo_line(line: &str) -> bool {
    let l = line.to_lowercase();
    ["promotional", "promo credit", "促銷", "促销", "優惠", "优惠", "推廣", "推广"].iter().any(|k| l.contains(k))
}

fn is_logged_out(text: &str) -> bool {
    let l = text.to_lowercase();
    let compact: String = l.chars().filter(|c| !c.is_whitespace()).collect();
    ["continuewithgoogle", "continuewithemail", "使用google繼續", "使用google继续", "使用google帳戶繼續", "使用google账号继续", "使用google帳號繼續", "使用電子郵件繼續", "使用电子邮件继续"].iter().any(|k| compact.contains(k))
}

const MONTHS: [&str; 12] = ["jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"];

fn ymd(y: i32, m: u32, d: u32) -> Option<NaiveDate> {
    NaiveDate::from_ymd_opt(y, m, d)
}

/// 一行裡所有日期（依出現順序）。支援 `MM/DD/YYYY`（第一段 > 12 當 DD/MM）、`YYYY-MM-DD`／`YYYY/MM/DD`、
/// `YYYY年M月D日`、`Nov 15, 2026`。
fn find_dates(line: &str) -> Vec<NaiveDate> {
    let mut out = Vec::new();
    for tok in line.split(|c: char| !(c.is_ascii_digit() || matches!(c, '/' | '-' | '.' | '年' | '月' | '日'))) {
        if tok.is_empty() {
            continue;
        }
        if let Some(d) = parse_numeric_date(tok) {
            out.push(d);
        }
    }
    let words: Vec<&str> = line.split(|c: char| c.is_whitespace() || c == ',').filter(|w| !w.is_empty()).collect();
    for w in words.windows(3) {
        let m = w[0].trim_end_matches('.').to_lowercase();
        if m.len() < 3 {
            continue;
        }
        if let Some(mi) = MONTHS.iter().position(|p| m.starts_with(p)) {
            if let (Ok(d), Ok(y)) = (w[1].trim_end_matches(|c: char| !c.is_ascii_digit()).parse::<u32>(), w[2].parse::<i32>()) {
                if let Some(date) = ymd(y, mi as u32 + 1, d) {
                    out.push(date);
                }
            }
        }
    }
    out
}

fn parse_numeric_date(tok: &str) -> Option<NaiveDate> {
    if tok.contains('年') {
        let t = tok.replace(['年', '月'], "-").replace('日', "");
        return parse_numeric_date(&t);
    }
    let parts: Vec<&str> = tok.split(['/', '-', '.']).collect();
    if parts.len() != 3 || parts.iter().any(|p| p.is_empty() || !p.chars().all(|c| c.is_ascii_digit())) {
        return None;
    }
    let n: Vec<u32> = parts.iter().map(|p| p.parse().unwrap_or(0)).collect();
    if parts[0].len() == 4 {
        return ymd(n[0] as i32, n[1], n[2]);
    }
    if parts[2].len() == 4 {
        let y = n[2] as i32;
        return if n[0] > 12 { ymd(y, n[1], n[0]) } else { ymd(y, n[0], n[1]) };
    }
    None
}

/// 解析 `get text body` 的頁面文字。
pub fn parse_console_billing(text: &str) -> ParseOutcome {
    let lines: Vec<&str> = text.lines().map(str::trim).filter(|l| !l.is_empty()).collect();

    let mut purchased: Option<f64> = None;
    for (i, l) in lines.iter().enumerate() {
        if !is_balance_label(l) {
            continue;
        }
        let same = money_tokens(l);
        if same.len() == 1 && !is_promo_line(l) {
            purchased = Some(same[0]);
            break;
        }
        if let Some(v) = lines.iter().skip(i + 1).take(8).find_map(|n| parse_money(n)) {
            purchased = Some(v);
            break;
        }
    }
    let Some(purchased_usd) = purchased else {
        return if is_logged_out(text) { ParseOutcome::LoggedOut } else { ParseOutcome::ParseFailed };
    };

    let mut promotions: Vec<Promotion> = Vec::new();
    let mut idx = 0;
    while idx < lines.len() {
        let l = lines[idx];
        let m = money_tokens(l);
        let is_pair = m.len() == 2 && {
            let r = residual_without_money(l);
            r.chars().count() <= 6 && !r.chars().any(|c| c.is_ascii_digit())
        };
        if !is_pair {
            idx += 1;
            continue;
        }
        let (remaining_usd, total_usd) = if m[0] <= m[1] { (m[0], m[1]) } else { (m[1], m[0]) };
        let mut dates: Vec<NaiveDate> = Vec::new();
        let mut j = idx + 1;
        while j < lines.len() && j <= idx + 6 {
            let n = lines[j];
            let nm = money_tokens(n);
            if nm.len() == 2 && residual_without_money(n).chars().count() <= 6 {
                break;
            }
            dates.extend(find_dates(n));
            if dates.len() >= 2 {
                break;
            }
            j += 1;
        }
        let expires_on = dates.iter().max().map(|d| format!("{:04}-{:02}-{:02}", d.year(), d.month(), d.day()));
        promotions.push(Promotion { remaining_usd, total_usd, expires_on });
        idx = j.max(idx + 1);
    }

    let promotional_usd = lines
        .iter()
        .filter(|l| is_promo_line(l))
        .find_map(|l| {
            let m = money_tokens(l);
            (m.len() == 1).then(|| m[0])
        })
        .unwrap_or_else(|| promotions.iter().map(|p| p.remaining_usd).sum());

    ParseOutcome::Ok(ConsoleBalanceData { purchased_usd, promotional_usd, promotions })
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Status {
    Ok,
    LoggedOut,
    ParseFailed,
    Error,
}

impl Status {
    fn as_str(self) -> &'static str {
        match self {
            Status::Ok => "ok",
            Status::LoggedOut => "logged_out",
            Status::ParseFailed => "parse_failed",
            Status::Error => "error",
        }
    }
}

#[derive(Debug, Clone)]
pub struct ConsoleSnapshot {
    pub status: Status,
    pub data: Option<ConsoleBalanceData>,
    pub fetched_at: String,
    pub error: Option<String>,
}

/// `GET /api/claude-api/balance` 的 `console` 物件。`snapshot` 為 `None` 且有在跑＝還沒讀到第一次。
pub fn console_json(snapshot: Option<&ConsoleSnapshot>, configured: bool) -> Value {
    if !configured {
        return json!({"status": "not_configured"});
    }
    let Some(s) = snapshot else {
        return json!({"status": "error", "error": "pending"});
    };
    let mut v = json!({"status": s.status.as_str(), "fetched_at": s.fetched_at});
    if let (Status::Ok, Some(d)) = (s.status, s.data.as_ref()) {
        v["purchased_usd"] = json!(d.purchased_usd);
        v["promotional_usd"] = json!(d.promotional_usd);
        v["total_usd"] = json!(d.total_usd());
        v["promotions"] = json!(d.promotions);
    }
    if let Some(e) = &s.error {
        v["error"] = json!(e);
    }
    v
}

/// 跑一條 agent-browser 指令；回 stdout。可替換成假的做測試。
pub trait BrowserRunner: Send + Sync {
    fn run(&self, args: Vec<String>, timeout: Duration) -> impl Future<Output = Result<String, String>> + Send;
}

pub struct RealRunner {
    exe: PathBuf,
}

impl RealRunner {
    pub fn new() -> Self {
        let home = std::env::var("HOME").unwrap_or_default();
        let local = Path::new(&home).join(".local/bin/agent-browser");
        Self { exe: if local.exists() { local } else { PathBuf::from("agent-browser") } }
    }
}

/// agent-browser 常是 symlink 鏈（例如 ~/.local/bin → ~/.local/node/bin → node_modules/…），終點是 node 腳本（shebang `env node`），
/// 而 daemon 的 PATH 不一定有 node 所在目錄（node 常在鏈中間那層）。把鏈上每個節點所在的目錄依序放到子行程 PATH 最前面（去重），原 PATH 接後面。純函式，方便測。
fn child_path(chain_dirs: &[PathBuf], orig: Option<&std::ffi::OsStr>) -> Option<std::ffi::OsString> {
    if chain_dirs.is_empty() {
        return None;
    }
    let mut paths: Vec<PathBuf> = Vec::new();
    for d in chain_dirs {
        if !paths.contains(d) {
            paths.push(d.clone());
        }
    }
    if let Some(o) = orig {
        for p in std::env::split_paths(o) {
            if !paths.contains(&p) {
                paths.push(p);
            }
        }
    }
    std::env::join_paths(paths).ok()
}

/// 沿 symlink 鏈逐跳解析（相對 target 以該 link 所在目錄解析，最多 16 跳防迴圈），回傳鏈上每個節點（含起點、終點）所在目錄，去重、保持順序。
fn exe_chain_dirs(exe: &Path) -> Vec<PathBuf> {
    let mut dirs: Vec<PathBuf> = Vec::new();
    let mut cur = exe.to_path_buf();
    for _ in 0..=16 {
        let Some(dir) = cur.parent().filter(|d| !d.as_os_str().is_empty()) else { break };
        let dir = dir.to_path_buf();
        if !dirs.contains(&dir) {
            dirs.push(dir.clone());
        }
        match std::fs::read_link(&cur) {
            Ok(t) => cur = if t.is_absolute() { t } else { dir.join(t) },
            Err(_) => break,
        }
    }
    dirs
}

impl BrowserRunner for RealRunner {
    fn run(&self, args: Vec<String>, timeout: Duration) -> impl Future<Output = Result<String, String>> + Send {
        let exe = self.exe.clone();
        async move {
            let mut cmd = tokio::process::Command::new(&exe);
            if let Some(p) = child_path(&exe_chain_dirs(&exe), std::env::var_os("PATH").as_deref()) {
                cmd.env("PATH", p);
            }
            cmd.args(&args).stdin(std::process::Stdio::null()).stdout(std::process::Stdio::piped()).stderr(std::process::Stdio::piped()).kill_on_drop(true);
            let out = tokio::time::timeout(timeout, cmd.output()).await.map_err(|_| "agent-browser timed out".to_string())?.map_err(|_| "agent-browser spawn failed".to_string())?;
            if !out.status.success() {
                let code = out.status.code().unwrap_or(-1);
                if String::from_utf8_lossy(&out.stderr).lines().next().is_some_and(|line| line.contains("Failed to connect")) {
                    return Err(format!("agent-browser connection failed (exit {code})"));
                }
                return Err(format!("agent-browser exited {code}"));
            }
            Ok(String::from_utf8_lossy(&out.stdout).into_owned())
        }
    }
}

fn args(parts: &[&str]) -> Vec<String> {
    parts.iter().map(|s| s.to_string()).collect()
}

fn remaining(deadline: Instant) -> Duration {
    deadline.saturating_duration_since(Instant::now()).max(Duration::from_secs(1))
}

/// 讀一次 Billing 頁。**一定** `close`，成功才把更新過的 cookie 寫回 `state_path`。
pub async fn fetch_once<R: BrowserRunner>(r: &R, state_path: &Path, shutdown: &CancellationToken) -> ConsoleSnapshot {
    let result = match StateDir::new(state_path) {
        Ok(dir) => {
            let tmp = dir.file();
            let deadline = Instant::now() + TOTAL_BUDGET;
            let query = async {
                let _ = close_browser(r).await;
                tokio::time::sleep(POST_CLOSE_WAIT.min(remaining(deadline))).await;
                fetch_inner(r, state_path, &tmp, deadline).await
            };
            let result = tokio::select! {
                biased;
                _ = shutdown.cancelled() => Err("agent-browser canceled".into()),
                result = query => result,
            };
            if let Err(e) = close_browser(r).await {
                tracing::warn!("claude console balance: close failed: {e}");
            }
            dir.cleanup().await;
            result
        }
        Err(e) => Err(e),
    };
    let fetched_at = am_base::db::iso_at(Utc::now());
    match result {
        Ok(ParseOutcome::Ok(d)) => ConsoleSnapshot { status: Status::Ok, data: Some(d), fetched_at, error: None },
        Ok(ParseOutcome::LoggedOut) => ConsoleSnapshot { status: Status::LoggedOut, data: None, fetched_at, error: None },
        Ok(ParseOutcome::ParseFailed) => ConsoleSnapshot { status: Status::ParseFailed, data: None, fetched_at, error: None },
        Err(e) => ConsoleSnapshot { status: Status::Error, data: None, fetched_at, error: Some(e) },
    }
}

async fn close_browser<R: BrowserRunner>(r: &R) -> Result<(), String> {
    tokio::time::timeout(CLOSE_BUDGET, r.run(args(&["--session", SESSION, "close"]), CLOSE_BUDGET))
        .await
        .map_err(|_| "agent-browser timed out".to_string())?
}

async fn fetch_inner<R: BrowserRunner>(r: &R, state_path: &Path, tmp: &Path, deadline: Instant) -> Result<ParseOutcome, String> {
    let state = state_path.to_string_lossy().into_owned();
    let mut attempt = 0;
    loop {
        match r.run(args(&["--session", SESSION, "--state", &state, "open", BILLING_URL]), remaining(deadline)).await {
            Ok(_) => break,
            Err(e) if attempt < OPEN_RETRIES && e.starts_with("agent-browser connection failed") && Instant::now() < deadline => {
                attempt += 1;
                tokio::time::sleep(OPEN_RETRY_EVERY.min(remaining(deadline))).await;
            }
            Err(e) => return Err(e),
        }
    }
    let mut outcome = ParseOutcome::ParseFailed;
    for _ in 0..MAX_POLLS {
        if Instant::now() >= deadline {
            return Err("timed out waiting for billing page".into());
        }
        tokio::time::sleep(POLL_EVERY.min(remaining(deadline))).await;
        let text = r.run(args(&["--session", SESSION, "get", "text", "body"]), remaining(deadline)).await?;
        outcome = parse_console_billing(&text);
        if outcome != ParseOutcome::ParseFailed {
            break;
        }
    }
    if matches!(outcome, ParseOutcome::Ok(_)) {
        if let Err(e) = save_state_back(r, state_path, tmp, deadline).await {
            tracing::warn!("claude console balance: state write-back skipped: {e}");
        }
    }
    Ok(outcome)
}

fn state_prefix(path: &Path) -> Option<String> {
    Some(format!(".{}.tmp", path.file_name()?.to_string_lossy()))
}

pub(crate) struct StateDir(PathBuf);

impl StateDir {
    pub(crate) fn new(path: &Path) -> Result<Self, String> {
        let parent = path.parent().ok_or("state_path")?;
        let prefix = state_prefix(path).ok_or("state_path")?;
        let dir = parent.join(format!("{prefix}-{:032x}", rand::random::<u128>()));
        create_state_dir(&dir).map_err(|_| "state_temp_create".to_string())?;
        Ok(Self(dir))
    }

    pub(crate) fn file(&self) -> PathBuf {
        self.0.join("state.json")
    }

    async fn cleanup(self) {
        let cleanup = tokio::task::spawn_blocking(move || drop(self));
        match tokio::time::timeout(CLEANUP_BUDGET, cleanup).await {
            Ok(Ok(())) => {}
            Ok(Err(_)) => tracing::warn!("console balance: state_temp_cleanup"),
            Err(_) => tracing::warn!("console balance: state_temp_cleanup_timeout"),
        }
    }
}

impl Drop for StateDir {
    fn drop(&mut self) {
        remove_state_dir(&self.0);
    }
}

#[cfg(unix)]
fn create_state_dir(path: &Path) -> io::Result<()> {
    use std::os::unix::fs::DirBuilderExt;
    std::fs::DirBuilder::new().mode(0o700).create(path)
}

#[cfg(windows)]
fn create_state_dir(path: &Path) -> io::Result<()> {
    if path.symlink_metadata().is_ok() {
        return Err(io::ErrorKind::AlreadyExists.into());
    }
    am_config::windows_fs::create_private_dir(path)
}

fn remove_state_dir(path: &Path) {
    if let Err(e) = std::fs::remove_dir_all(path) {
        if e.kind() != io::ErrorKind::NotFound {
            tracing::warn!("console balance: state_temp_cleanup");
        }
    }
}

fn clean_stale_state_files(state_path: &Path) {
    let (Some(dir), Some(prefix)) = (state_path.parent(), state_prefix(state_path)) else { return };
    let entries = match std::fs::read_dir(dir) {
        Ok(entries) => entries,
        Err(e) => {
            if e.kind() != io::ErrorKind::NotFound {
                tracing::warn!("console balance: state_temp_scan");
            }
            return;
        }
    };
    let now = SystemTime::now();
    for entry in entries.flatten() {
        let name = entry.file_name();
        let Some(suffix) = name.to_str().and_then(|name| name.strip_prefix(&prefix)) else { continue };
        let Ok(info) = std::fs::symlink_metadata(entry.path()) else { continue };
        if !info.modified().ok().and_then(|t| now.duration_since(t).ok()).is_some_and(|age| age > STALE_AGE) {
            continue;
        }
        if info.is_dir() && suffix.strip_prefix('-').is_some_and(|nonce| {
            nonce.len() == 32 && nonce.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        }) {
            remove_state_dir(&entry.path());
        } else if info.is_file() && !suffix.is_empty() && suffix.bytes().all(|b| b.is_ascii_digit()) {
            if let Err(e) = std::fs::remove_file(entry.path()) {
                if e.kind() != io::ErrorKind::NotFound {
                    tracing::warn!("console balance: state_temp_cleanup");
                }
            }
        }
    }
}

fn absolute_state_path(file: &str) -> Option<PathBuf> {
    if file.is_empty() {
        return None;
    }
    let home = std::env::var("HOME").unwrap_or_default();
    std::path::absolute(crate::config::expand_home(file, &home)).ok()
}

pub(crate) fn configured_state_path(file: &str, enabled: bool, cleanup: bool) -> Option<PathBuf> {
    let path = absolute_state_path(file)?;
    if cleanup {
        clean_stale_state_files(&path);
    }
    (enabled && path.is_file()).then_some(path)
}

async fn save_state_back<R: BrowserRunner>(r: &R, state_path: &Path, tmp: &Path, deadline: Instant) -> Result<(), String> {
    create_private_file(tmp).map_err(|_| "state_temp_create")?;
    r.run(args(&["--session", SESSION, "state", "save", &tmp.to_string_lossy()]), remaining(deadline)).await?;
    check_state_file(tmp)?;
    validate_state_file(tmp)?;
    replace_state_file(tmp, state_path)
}

fn check_state_file(path: &Path) -> Result<(), String> {
    if std::fs::symlink_metadata(path).is_ok_and(|info| info.is_file()) {
        Ok(())
    } else {
        Err("state_temp_type".into())
    }
}

pub(crate) fn replace_state_file(tmp: &Path, state_path: &Path) -> Result<(), String> {
    check_state_file(tmp)?;
    set_mode_600(tmp).map_err(|_| "state_temp_chmod")?;
    std::fs::rename(tmp, state_path).map_err(|_| "state_replace".into())
}

#[cfg(unix)]
pub(crate) fn create_private_file(p: &Path) -> io::Result<std::fs::File> {
    use std::os::unix::fs::OpenOptionsExt;
    std::fs::OpenOptions::new().write(true).create_new(true).mode(0o600).open(p)
}

#[cfg(unix)]
pub(crate) fn set_mode_600(p: &Path) -> std::io::Result<()> {
    use std::os::unix::fs::PermissionsExt;
    std::fs::set_permissions(p, std::fs::Permissions::from_mode(0o600))
}

/// 寫回前確認新檔是 JSON 且至少有一個 cookie，免得把好的登入態換成壞檔。內容不外洩。
fn validate_state_file(p: &Path) -> Result<(), String> {
    let s = std::fs::read_to_string(p).map_err(|_| "state_temp_read")?;
    let v: Value = serde_json::from_str(&s).map_err(|_| "saved state is not JSON".to_string())?;
    match v.get("cookies").and_then(|c| c.as_array()) {
        Some(c) if !c.is_empty() => Ok(()),
        _ => Err("saved state has no cookies".into()),
    }
}

/// 設定現在要不要跑、登入態檔在哪；不跑回 `None`（含檔案不存在）。
async fn active_state_path(app: &Arc<App>, cleanup: bool) -> Option<(PathBuf, Duration)> {
    let cfg = app.cfg.get().await;
    let c = &cfg.claude_api;
    let path = configured_state_path(&c.console_state_file, c.console_balance_enabled, cleanup)?;
    let mins = c.console_balance_interval_minutes.max(5);
    Some((path, Duration::from_secs(mins * 60)))
}

/// 讀一次並放進快照；不該跑就清掉快照。
pub async fn refresh(app: &Arc<App>) -> Option<Duration> {
    let Some((path, every)) = active_state_path(app, true).await else {
        *app.claude_api.console_balance.lock().unwrap_or_else(|e| e.into_inner()) = None;
        return None;
    };
    if app.shutdown.is_cancelled() {
        return None;
    }
    let snap = fetch_once(&RealRunner::new(), &path, &app.shutdown).await;
    if app.shutdown.is_cancelled() {
        return None;
    }
    if snap.status != Status::Ok {
        tracing::warn!(status = snap.status.as_str(), error = snap.error.as_deref().unwrap_or(""), "claude console balance: fetch did not succeed");
    }
    *app.claude_api.console_balance.lock().unwrap_or_else(|e| e.into_inner()) = Some(snap);
    Some(every)
}

/// 開機後先讀一次，之後每 `console_balance_interval_minutes` 讀一次。測試不起。
pub fn spawn_ticker(app: &Arc<App>) {
    if cfg!(test) {
        return;
    }
    let app = app.clone();
    let tasks = app.background_tasks.clone();
    am_base::background_loop::spawn_named(&tasks, "claude console balance", async move {
        loop {
            let wait = refresh(&app).await.unwrap_or(Duration::from_secs(300));
            tokio::select! {
                _ = app.shutdown.cancelled() => return,
                _ = tokio::time::sleep(wait) => {}
            }
        }
    });
}

/// `GET /api/claude-api/balance` 用。
pub async fn current_json(app: &Arc<App>) -> Value {
    let configured = active_state_path(app, false).await.is_some();
    let snap = app.claude_api.console_balance.lock().unwrap_or_else(|e| e.into_inner()).clone();
    console_json(snap.as_ref(), configured)
}

#[cfg(test)]
mod tests;

#[cfg(windows)]
pub(crate) fn create_private_file(p: &Path) -> io::Result<std::fs::File> {
    am_config::windows_fs::create_private_truncate(p)
}

#[cfg(windows)]
pub(crate) fn set_mode_600(p: &Path) -> std::io::Result<()> {
    am_config::windows_fs::read_private(p).map(drop)
}
