//! 手機版重新登入失效的 claude 身份（issue #838，使用者 2026-10-04）：`POST /hosts/{host}/identities/{identity}/login`
//! 開的臨時登入 pane 裡，`claude auth login` 把 OAuth 網址與「Paste code here if prompted >」只畫在終端；手機上要選取一長串
//! 網址、再把 code 貼回終端幾乎做不到。這裡讓網頁直接拿到網址（「打開登入網站」）、把 code 打進**那個登入 pane**。
//!
//! * **只認 daemon 自己開的登入 pane**：[`register`] 記 `(host, pane_id) → identity`（只有 claude 的登入，登出與別的 kind 不記），
//!   pane 被關（watcher 收尾、手動關）就 [`forget`]。不在帳上的 pane 一律 404——這兩個端點不是任意 pane 的讀寫通道。
//!   帳上另記開 pane 當時的 `HostShell.created_at`，pane id 之後被別的 shell 重用也對不上。
//! * **網址與 code 不進 log／事件**：網址只在 `GET …/login` 的回應裡（`Cache-Control: no-store`）；code 只經過 `POST …/login/code`
//!   的 body 到 `pane.send_text`，沒有任何一行 tracing 帶它們，也不推 WS。
//! * **畫面對不上就不送**：送 code 前現讀畫面，最後一個非空行必須正好是等 code 的提示（`Paste code here if prompted >`；
//!   CLI 吐出錯誤或已經結束，那一行後面就有字或換成 shell 提示），而且 pane 的前景程序還是 `claude`；對不上回 409 `not_awaiting_code`，
//!   一個字都沒打。code 只收 OAuth code 會有的字元（`A-Za-z0-9_.~#:/+=%-`，最長 1024）：萬一 CLI 在讀畫面與打字之間結束、
//!   字落進 shell，也不是能執行的東西。
//! * 畫面用 `recent_unwrapped` 讀（herdr 把折行還原成一整行）；舊式折行讀法（網址被終端寬度硬折成幾列、中間沒有空白）也接得起來。
//!
//! 送出之後等 CLI 的反應最多 [`OUTCOME_WAIT`]：看到 `Login failed: …` 就把那一句回給網頁（pane 隨後會被 watcher 收掉，網頁來不及讀）。
//! 成功與否仍以 watcher 的重驗為準（身份列的登入狀態），這裡不猜。

use crate::lc_error::{LcError, LcResult};
use serde_json::json;
use std::collections::{HashMap, HashSet};
use std::sync::Mutex;
use std::time::{Duration, Instant};

/// 等 code 的提示整行。claude 2.1.289 實測；之後改字就會變成「不在等 code」——fail closed，終端照樣能貼。
pub const PROMPT: &str = "Paste code here if prompted >";
/// 送出之後最多等多久看 CLI 的反應。
pub const OUTCOME_WAIT: Duration = Duration::from_secs(8);
pub const OUTCOME_POLL: Duration = Duration::from_millis(500);
/// 登入 pane 最多活多久（watcher 的上限是 15 分鐘）；帳上的紀錄只多留一點。
pub const MAX_AGE: Duration = Duration::from_secs(20 * 60);
pub const MAX_CODE_LEN: usize = 1024;
const MAX_URL_LEN: usize = 4096;
pub const READ_LINES: u32 = 80;

pub struct Entry {
    pub identity: String,
    /// `claude`（貼 code）或 `codex`（裝置碼：網站上輸入畫面的碼，不用貼回來）。
    pub kind: String,
    /// 開 pane 當時 `HostShell.created_at`：pane id 被重用時對不上。
    pub shell_created_at: String,
    pub opened: Instant,
    pub code_sent: bool,
    pub menu_picks: u8,
    pub quit_sent: bool,
}

/// `App.login_panes`：掛在 App 上而不是 process 全域（同一個 process 裡的另一個 App，例如測試，pane id 會撞）。
pub type Registry = Mutex<HashMap<(String, String), Entry>>;
pub type Reservations = Mutex<HashSet<(String, String)>>;

/// Host reconfiguration invalidates the old pane authority and any opening login reservation.
pub fn forget_host(app: &(impl crate::login_assist::LoginPanes + crate::login_assist::LoginReservations), host: &str) {
    let mut reservations = app.login_reservations().lock().unwrap_or_else(|e| e.into_inner());
    reservations.retain(|(entry_host, _)| entry_host != host);
    app.login_panes().lock().unwrap_or_else(|e| e.into_inner()).retain(|(entry_host, _), _| entry_host != host);
}

/// pane 關了（watcher 收尾、手動關）。
pub fn forget(app: &impl crate::login_assist::LoginPanes, host: &str, pane_id: &str) {
    app.login_panes().lock().unwrap_or_else(|e| e.into_inner()).remove(&(host.to_string(), pane_id.to_string()));
}

#[allow(dead_code)]
pub fn is_registered(app: &impl LoginPanes, host: &str, pane_id: &str) -> bool {
    let key = (host.to_string(), pane_id.to_string());
    let panes = app.login_panes().lock().unwrap_or_else(|e| e.into_inner());
    panes.get(&key).is_some_and(|e| e.opened.elapsed() < MAX_AGE)
}

/// 畫面上看得出來的登入進度（純函式，不碰 pane）。
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct LoginScreen {
    /// OAuth 網址（原樣；已驗過是 claude 的 https 網址）。
    pub url: Option<String>,
    /// 最後一個非空行正好是等 code 的提示。
    pub awaiting_code: bool,
    /// CLI 吐出的失敗說明（`Login failed: …`）。
    pub failure: Option<String>,
    /// codex 裝置碼登入：網站上要輸入的一次性碼（`WL4L-OTCJ9` 這種）。claude 永遠 `None`。
    pub device_code: Option<String>,
}

fn is_url_char(c: char) -> bool {
    c.is_ascii_alphanumeric() || "-._~:/?#[]@!$&'()*+,;=%".contains(c)
}

/// 只把 claude 的登入網址交給網頁：https、host 是 claude.com／claude.ai／anthropic.com（含子網域）、是 oauth authorize。
/// 畫面是任意終端輸出，不能讓它塞一個別的網址給「打開登入網站」。
pub fn is_login_url(url: &str) -> bool {
    let Some(rest) = url.strip_prefix("https://") else { return false };
    if url.len() > MAX_URL_LEN || !url.chars().all(is_url_char) {
        return false;
    }
    let host = rest.split(['/', '?', '#']).next().unwrap_or("");
    if host.contains('@') || host.contains(':') {
        return false;
    }
    let ok_host = ["claude.com", "claude.ai", "anthropic.com"].iter().any(|d| host == *d || host.ends_with(&format!(".{d}")));
    ok_host && rest[host.len()..].contains("/oauth/authorize")
}

/// codex 裝置碼登入（`codex login --device-auth`，codex 0.166.0 實測）：網址固定，一次性碼印在
/// `Enter this one-time code (expires in 15 minutes)` 的下一個非空行。CLI 自己輪詢，網頁不用送任何東西回去。
pub const CODEX_DEVICE_URL: &str = "https://auth.openai.com/codex/device";

/// 一次性碼：英數字與 `-`（實測 `WL4L-OTCJ9`），長度 4–24；畫面是任意輸出，不符合就不取。
pub fn valid_device_code(code: &str) -> bool {
    (4..=24).contains(&code.len()) && code.chars().all(|c| c.is_ascii_alphanumeric() || c == '-')
}

/// 裝置碼流程的 kind：到登入網站輸入（或確認）畫面上的碼，不貼回終端。
pub fn is_device_flow(kind: &str) -> bool {
    matches!(kind, "codex" | "muse")
}

pub fn parse_device_screen(text: &str) -> LoginScreen {
    let lines: Vec<&str> = text.lines().map(|l| l.trim_end_matches('\r').trim()).collect();
    let mut out = LoginScreen::default();
    if lines.iter().any(|l| l.contains(CODEX_DEVICE_URL)) {
        out.url = Some(CODEX_DEVICE_URL.to_string());
    }
    if let Some(at) = lines.iter().position(|l| l.to_ascii_lowercase().contains("one-time code")) {
        out.device_code = lines[at + 1..].iter().find(|l| !l.is_empty()).filter(|c| valid_device_code(c)).map(|c| c.to_string());
    }
    out.failure = failure_line(&lines);
    out
}

fn failure_line<S: AsRef<str>>(lines: &[S]) -> Option<String> {
    lines.iter().rev().find_map(|l| {
        let l = l.as_ref();
        let at = l.find("Login failed")?;
        Some(l[at..].trim().chars().take(200).collect::<String>())
    })
}

pub fn parse_screen(text: &str) -> LoginScreen {
    let lines: Vec<&str> = text.lines().map(|l| l.trim_end_matches('\r')).collect();
    let mut out = LoginScreen::default();
    'find: for (i, line) in lines.iter().enumerate().rev() {
        let Some(at) = line.find("https://") else { continue };
        let mut url: String = line[at..].split_whitespace().next().unwrap_or("").to_string();
        let token_ends_line = line[at..].trim_end().len() == url.len();
        if token_ends_line {
            for next in &lines[i + 1..] {
                let t = next.trim_end();
                if t.is_empty() || t.chars().any(char::is_whitespace) || !t.chars().all(is_url_char) {
                    break;
                }
                url.push_str(t);
            }
        }
        if is_login_url(&url) {
            out.url = Some(url);
            break 'find;
        }
    }
    let last = lines.iter().rev().map(|l| l.trim()).find(|l| !l.is_empty());
    out.awaiting_code = last == Some(PROMPT);
    out.failure = failure_line(&lines);
    out
}

pub const AGY_CODE_PROMPT: &str = "If you aren't automatically redirected, paste the authorization code below:";
pub const AGY_MENU_TITLE: &str = "Select login method:";
pub const AGY_MENU_GOOGLE: &str = "1. Google OAuth";
const AGY_FAILURE_PREFIX: &str = "Got an error:";
const AGY_BACK_HINT: &str = "Press any key to go back.";
pub const AGY_MAX_MENU_PICKS: u8 = 3;

/// agy 的授權網址只收 https、host 正好是 accounts.google.com、路徑是 `/o/oauth2/`（agy 1.5.14 實測印的就是這個）。
pub fn is_agy_login_url(url: &str) -> bool {
    let Some(rest) = url.strip_prefix("https://") else { return false };
    if url.len() > MAX_URL_LEN || !url.chars().all(is_url_char) {
        return false;
    }
    let host = rest.split(['/', '?', '#']).next().unwrap_or("");
    host == "accounts.google.com" && rest[host.len()..].starts_with("/o/oauth2/")
}

/// agy 登入選單目前停在哪一項：`Some(true)`＝游標在 Google OAuth、`Some(false)`＝選單在但游標在別項、`None`＝不是選單畫面。
pub fn agy_menu_cursor(text: &str) -> Option<bool> {
    let lines: Vec<&str> = text.lines().map(str::trim).collect();
    let at = lines.iter().position(|l| *l == AGY_MENU_TITLE)?;
    let options = &lines[at + 1..];
    let on_google = options.iter().any(|l| l.strip_prefix('>').is_some_and(|r| r.trim() == AGY_MENU_GOOGLE));
    let has_google = options.iter().any(|l| l.trim_start_matches('>').trim() == AGY_MENU_GOOGLE);
    has_google.then_some(on_google)
}

/// agy（1.5.14 實測）的登入畫面：網址被 TUI 以固定寬度折成幾列（每列前面一個空白）、等 code 的提示是
/// `If you aren't automatically redirected, paste the authorization code below:`（輸入框在它下面，畫面較矮時被捲出去，所以不能要求它是最後一行）。
pub fn parse_agy_screen(text: &str) -> LoginScreen {
    let lines: Vec<&str> = text.lines().map(|l| l.trim_end_matches('\r').trim()).collect();
    let mut out = LoginScreen::default();
    for (i, line) in lines.iter().enumerate().rev() {
        if !line.starts_with("https://") {
            continue;
        }
        let mut url = line.to_string();
        for next in &lines[i + 1..] {
            if next.is_empty() || next.chars().any(char::is_whitespace) || !next.chars().all(is_url_char) {
                break;
            }
            url.push_str(next);
        }
        if is_agy_login_url(&url) {
            out.url = Some(url);
            break;
        }
    }
    out.failure = lines.iter().rev().find_map(|l| l.starts_with(AGY_FAILURE_PREFIX).then(|| l.chars().take(200).collect::<String>()));
    let prompt_at = lines.iter().rposition(|l| *l == AGY_CODE_PROMPT);
    out.awaiting_code = prompt_at.is_some_and(|at| !lines[at + 1..].iter().any(|l| l.starts_with(AGY_FAILURE_PREFIX) || *l == AGY_BACK_HINT));
    out
}

/// code 只收 OAuth code 會有的字元；空的、太長、含空白或 shell 會當成語法的字元一律不收。
pub fn valid_code(code: &str) -> bool {
    !code.is_empty() && code.len() <= MAX_CODE_LEN && code.chars().all(|c| c.is_ascii_alphanumeric() || "_.~#:/+=%-".contains(c))
}

pub struct Target {
    pub identity: String,
    pub kind: String,
    pub code_sent: bool,
}

pub(crate) fn code_already_sent() -> LcError {
    LcError::conflict(
        "code_already_sent",
        json!({"sent": false, "message": "這個登入終端已送過 code；請等結果，或關閉終端後重新登入"}),
    )
}

pub fn claim_code_send(app: &impl crate::login_assist::LoginPanes, host: &str, pane_id: &str) -> LcResult<()> {
    let key = (host.to_string(), pane_id.to_string());
    let mut panes = app.login_panes().lock().unwrap_or_else(|e| e.into_inner());
    let entry = panes
        .get_mut(&key)
        .filter(|e| e.opened.elapsed() < MAX_AGE)
        .ok_or_else(|| LcError::NotFound("login pane".into()))?;
    if entry.code_sent {
        return Err(code_already_sent());
    }
    entry.code_sent = true;
    Ok(())
}

/// 登入輔助開出的 pane。（欄位在 `App`，由 composition 層 `app_ports_p0` 實作這個窄能力。）
pub trait LoginPanes: Send + Sync {
    fn login_panes(&self) -> &crate::login_assist::Registry;
}

/// 登入殼的保留名單。（欄位在 `App`，由 composition 層 `app_ports_p0` 實作這個窄能力。）
pub trait LoginReservations: Send + Sync {
    fn login_reservations(&self) -> &crate::login_assist::Reservations;
}
