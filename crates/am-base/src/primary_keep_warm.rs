//! 主力 bot 的 prompt cache 保溫（58 分）與熱壓（SPEC §6.5k，使用者 2026-10-04；2026-12-05 #2324 改為保溫後再 58 分、20 萬 token）。
//! 名詞：58 分那則叫**保溫**（keep-warm），bot 對它的回覆叫**保溫回覆**，壓縮叫**熱壓**（warm compact），過了 TTL 叫**涼掉**（cold）。
//!
//! 使用者原話（2026-10-04）：「主力的規則如下：當 cache 至 58 分鐘時，下一個 prompt "any updates"，來讓 cache 延長，且 cache 時間照樣上數，
//! 達 110 分鐘時，強制做壓縮」；2026-12-05：「那我要 58 分鐘做保溫，之後重置，58 後才對 200K 做壓縮」。
//!
//! * **活動年齡**＝距離 [`cache_clock`] 推算的最後一次**真的**活動（`last_api_at`）。保溫回合本身不算活動
//!   （`turns.client_request_id` 以 [`KEEP_WARM_CRID_PREFIX`] 開頭，`cache_clock` 的最近回合 SQL 排除它；保溫期間的 statusLine 指紋變化
//!   由 [`window_open`] 擋掉），所以送完保溫年齡照樣往上數，直到下一次真的活動才歸零。
//!   cache 熱度先讀 statusLine 的 `prompt_cache`（[`statusline_cache_age`]，#2320），沒有才以 `max(last_api_at, cache_kept_warm_at)` 推算；時間來源沿用 [`cache_clock`]。
//! * 年齡 ≥ [`KEEP_WARM_AFTER_SECS`]、cache 未過 TTL、這個錨點之後還沒保溫過：透過 `TurnControl` 送
//!   [`KEEP_WARM_TEXT`]，`client_request_id = keep-warm:<錨點>`（同一錨點冪等）。保溫錯過 TTL 就不補送。
//! * 熱壓（預設，#2324）：這個錨點之後已保溫成功，**保溫之後**再過約 58 分（cache 年齡落在 [`KEEP_WARM_AFTER_SECS`] 減 2 分到 58 分的視窗內，
//!   `cache_age ≤ TTL − 2 分` 才算熱），context 達 [`HOT_COMPACT_MIN_TOKENS_CLAUDE`]（20 萬 token），這個錨點之後還沒壓縮過：透過
//!   `TurnControl` 呼叫 `/compact`，並以 `SystemMessageWriter` 記下聊天室說明。沒保溫成功（略過、cache 已涼）就不熱壓，等真的活動重新計時。
//!   角色 policy／bot 覆寫明確設了 `hot_compact_after_min`（從錨點算）或 `hot_compact_min_pct`（百分比）時照舊規則（[`CompactRule::Anchored`]）。
//! * 對象只有主力（`bots.is_primary`）的 claude（codex 的 cache 不因閒置冷掉，不保溫也不熱壓，使用者 2026-10-24），run 在跑、`agent_status == idle`、沒有在飛或排隊的回合。`blocked`（停在問題／
//!   權限提示）絕不送——打進去的字會變成回答那個問題。
//! * **不用保溫**（`keep_warm_skip` 表，使用者按鈕；網頁畫冰凍圖示）：這顆主力「這一輪閒置」不保溫；context 超過熱壓門檻時，在 cache
//!   到期前 [`FROZEN_COMPACT_LEAD_SECS`] 壓一次（[`decide_frozen`]），省下次回來重寫整段 context。錨點（真的活動）晚於按下的時間就自動恢復，
//!   持久（daemon 重啟不忘）。
//!
//! 「這個錨點之後是否做過」不放記憶體：保溫看有沒有 `keep-warm:`（舊資料 `keepalive:`）回合比錨點晚；壓縮以 `primary_cache_actions`
//! 的收據為準（先 claim 再送，同一錨點只會有一列；舊資料另看比錨點晚的系統訊息 [`WARM_COMPACT_NOTE_PREFIX`]）。系統訊息只是聊天室看得到的
//! 說明：寫失敗會補寫（[`retry_pending_notes`]），不會因此重壓。daemon 重啟後不會重做。

use crate::cache_clock::{self, KEEP_WARM_CRID_PREFIX, WARM_COMPACT_NOTE_PREFIX};
use crate::db;
use am_core::{PromptRequest, TurnError};
use am_ports::{Clock, DbContext, EventSink, SystemMessageWriter, TurnControl};
use sqlx::SqlitePool;
use std::collections::HashMap;
use std::sync::{Mutex, OnceLock};
use std::time::{Duration, Instant};

/// 閒置到這麼久（活動年齡，秒）就考慮保溫。TTL 是 60 分鐘，留 2 分鐘餘裕。
pub const KEEP_WARM_AFTER_SECS: i64 = 58 * 60;
/// claude 熱壓的 context 門檻（token，#2324）：達這個數才壓；讀不到 token 數保守不壓。
pub const HOT_COMPACT_MIN_TOKENS_CLAUDE: f64 = 200_000.0;
/// claude 的百分比門檻（使用者 2026-10-05）：只給「不用保溫」（冰凍）路徑沿用（#2324 不動它）。
pub const WARM_COMPACT_MIN_CONTEXT_PCT_CLAUDE: f64 = 30.0;

/// 冰凍路徑與明確設了 `hot_compact_min_pct` 以外的百分比預設；沒有熱壓的 kind（codex 不會涼掉、grok 沒有 TTL）回 `None`；agy 的熱壓用 token 門檻（[`HOT_COMPACT_MIN_TOKENS_CLAUDE`]），這裡同樣回 `None`。
pub fn warm_compact_min_context_pct(kind: &str) -> Option<f64> {
    match kind {
        "claude" => Some(WARM_COMPACT_MIN_CONTEXT_PCT_CLAUDE),
        _ => None,
    }
}
/// 壓縮至少要在 cache TTL 到期前留這麼多時間（剩餘須 ≥ 這個值）。
const WARM_COMPACT_TTL_MARGIN_SECS: i64 = 2 * 60;
/// 「不用保溫」的主力（冰凍）在 cache 到期前這麼久就壓縮（使用者 2026-10-14）：比照 claude 原生閒置壓縮約 54 分的時機，
/// 趁 cache 還熱、讀 context 很便宜時把它壓小，下次回來只要重寫摘要。
pub const FROZEN_COMPACT_LEAD_SECS: i64 = 6 * 60;
/// 送進去的保溫 prompt。
pub const KEEP_WARM_TEXT: &str = "any updates";
/// 保溫視窗至少開這麼久才允許被關（送出到 hook 回報 working 之間有空窗）。
pub const WINDOW_MIN: Duration = Duration::from_secs(60);
/// 視窗最多開這麼久（保險：回合沒收尾也不能永遠擋住 statusLine 活動）。
pub const WINDOW_MAX: Duration = Duration::from_secs(15 * 60);
/// 回合收尾後，statusLine 還會再來幾次重繪；視窗再撐這麼久才關。
pub const WINDOW_GRACE: Duration = Duration::from_secs(20);
/// 視窗收掉之後，statusLine 的 API 指紋變化還是當成保溫回音的時間（#1885）：claude 在回覆後閒置幾分鐘會自己打背景 API
/// （實測約 5 分鐘），遠端 statusLine 也可能晚到；它們不是真的活動，否則錨點前移、每小時再保溫一次停不下來。
/// 真的活動（使用者在 pane 打字、bot 自己開新回合）有回合紀錄，錨點照回合時間算，不靠 statusLine。
pub const WINDOW_ECHO: Duration = Duration::from_secs(15 * 60);
/// 熱壓之後這麼久內冒出來的「活動」算壓縮自己造成的（`/compact` 讓 statusLine 指紋變、hook 報 working），
/// 不當成新的錨點；否則閒置的主力每兩小時就保溫＋壓縮一輪，永遠停不下來。真的活動晚於這段才重新計時。
pub const WARM_COMPACT_ECHO_SECS: i64 = 10 * 60;

#[derive(Debug, Clone, Copy)]
struct Window {
    opened: Instant,
    closed: Option<Instant>,
}

fn windows() -> &'static Mutex<HashMap<String, Window>> {
    static S: OnceLock<Mutex<HashMap<String, Window>>> = OnceLock::new();
    S.get_or_init(Default::default)
}

#[cfg(feature = "test-hooks")]
#[doc(hidden)]
pub fn age_window_opened_for_test(run_id: &str, age: Duration) {
    if let Some(window) = windows().lock().unwrap_or_else(|e| e.into_inner()).get_mut(run_id) {
        window.opened = Instant::now() - age;
    }
}

#[cfg(feature = "test-hooks")]
#[doc(hidden)]
pub fn age_window_closed_for_test(run_id: &str, age: Duration) {
    if let Some(window) = windows().lock().unwrap_or_else(|e| e.into_inner()).get_mut(run_id) {
        window.closed = Some(Instant::now() - age);
    }
}

/// 視窗結束的時間：送出起最長 [`WINDOW_MAX`]，回合收尾（`closed`）後最多再撐 [`WINDOW_GRACE`]，取先到的。
/// 回音期從這一刻起算 [`WINDOW_ECHO`]；視窗與回音期用同一份時間戳即時推算，不靠巡邏在兩者之間接手（#1885）。
fn window_end(w: &Window) -> Instant {
    let max_end = w.opened + WINDOW_MAX;
    w.closed.map_or(max_end, |c| max_end.min(c + WINDOW_GRACE))
}

fn is_open(w: &Window, now: Instant) -> bool {
    now >= w.opened && now < window_end(w)
}

fn is_echo(w: &Window, now: Instant) -> bool {
    let end = window_end(w);
    now >= end && now < end + WINDOW_ECHO
}

/// 這個 run 現在是否在保溫回合的視窗裡（送出保溫起、回合收尾後再寬限一下）。視窗裡的 statusLine API 指紋變化與 `working` 都不算活動。
pub fn window_open(run_id: &str) -> bool {
    windows().lock().unwrap_or_else(|e| e.into_inner()).get(run_id).is_some_and(|w| is_open(w, Instant::now()))
}

/// 這個 run 是否在保溫視窗收掉之後的回音期（[`WINDOW_ECHO`]）：期間 statusLine 的 API 指紋變化不算活動。
/// 與 [`window_open`] 看同一筆時間戳，視窗一結束（寬限到期或最長期限到）回音期就即時接上。
pub fn echo_open(run_id: &str) -> bool {
    windows().lock().unwrap_or_else(|e| e.into_inner()).get(run_id).is_some_and(|w| is_echo(w, Instant::now()))
}

pub fn open_window(run_id: &str) {
    windows().lock().unwrap_or_else(|e| e.into_inner()).insert(run_id.to_string(), Window { opened: Instant::now(), closed: None });
}

pub fn drop_window(run_id: &str) {
    windows().lock().unwrap_or_else(|e| e.into_inner()).remove(run_id);
}

/// 重啟補回用的視窗，`ago` 把「多久以前」換成 `Instant`（往回推不動、開機不久就退成現在，保護只會偏長）。
/// `closed_ago`＝`Some`：收尾時間已知（保溫回覆的 `completed_at`），只剩回音期；`None`：只知道送出時間（熱壓收據），
/// 不知道壓縮何時完成，保守當視窗從送出起一直開到 [`WINDOW_MAX`]（之後巡邏看到閒置再收，照常銜接回音期）。
fn restored_window(opened_ago: Duration, closed_ago: Option<Duration>) -> Window {
    let now = Instant::now();
    let ago = |d: Duration| now.checked_sub(d).unwrap_or(now);
    Window { opened: ago(opened_ago), closed: closed_ago.map(ago) }
}

/// daemon 重啟後把保溫／熱壓視窗補回來（視窗只在記憶體，#1285）：還在跑的 run 上，保溫回合還在飛、或剛收尾不到
/// `WINDOW_MIN + WINDOW_GRACE`，就重開視窗；之後照常由巡邏的 `settle_window` 收。回傳補回的視窗數。
/// 已收掉、還在回音期的也補回，使重啟前後保護一致（#1885）：
/// * 保溫回覆：收尾時間取回合 `completed_at`（真的完成時間），保護到收尾＋`WINDOW_GRACE`＋`WINDOW_ECHO`。
/// * 熱壓：收據的 `done_at`／`claimed_at` 是 `/compact` **送出**的時間，壓縮要跑多久不知道，所以保守補回「從送出起視窗開到 `WINDOW_MAX`」，
///   再接 `WINDOW_ECHO`（送出＋15 分＋15 分內都保護）；巡邏看到閒置後照常收，不會比正常執行短。
///
/// 正常執行的收尾時刻是巡邏第一次看到閒置；保溫回覆補回用回合完成時間，兩者最多差一個巡邏週期（補回的回音期只會偏短一點點）。
/// 同一個 run 兩種都有就取保護結束較晚的那個。時間字串是 `db::now()` 那種定寬 UTC，字串比較就是時間比較。
pub async fn rearm_windows(pool: &SqlitePool) -> anyhow::Result<usize> {
    let cutoff = db::iso_in(-((WINDOW_MIN + WINDOW_GRACE).as_secs() as i64));
    let runs: Vec<String> = sqlx::query_scalar(&format!(
        "SELECT DISTINCT t.run_id FROM turns t JOIN runs r ON r.id = t.run_id
          WHERE r.state IN ('starting','running') AND {}
            AND (t.status = 'in_flight'
                 OR (t.status IN ('completed','completed_fallback') AND t.completed_at >= ?))",
        cache_clock::keep_warm_crid_sql("t.client_request_id")
    ))
    .bind(cutoff)
    .fetch_all(pool)
    .await?;
    for run_id in &runs {
        open_window(run_id);
    }
    let replied: Vec<(String, String)> = sqlx::query_as(&format!(
        "SELECT t.run_id, MAX(t.completed_at) FROM turns t JOIN runs r ON r.id = t.run_id
          WHERE r.state IN ('starting','running') AND {}
            AND t.status IN ('completed','completed_fallback') AND t.completed_at >= ?
          GROUP BY t.run_id",
        cache_clock::keep_warm_crid_sql("t.client_request_id")
    ))
    .bind(db::iso_in(-((WINDOW_GRACE + WINDOW_ECHO).as_secs() as i64)))
    .fetch_all(pool)
    .await?;
    let compacts: Vec<(String, String)> = sqlx::query_as(
        "SELECT a.run_id, MAX(COALESCE(a.done_at, a.claimed_at)) FROM primary_cache_actions a JOIN runs r ON r.id = a.run_id
          WHERE r.state IN ('starting','running') AND a.kind = 'warm_compact' AND COALESCE(a.done_at, a.claimed_at) >= ?
          GROUP BY a.run_id",
    )
    .bind(db::iso_in(-((WINDOW_MAX + WINDOW_ECHO).as_secs() as i64)))
    .fetch_all(pool)
    .await?;
    let now = chrono::Utc::now();
    let ago = |at: &str| db::parse_ts(at).map(|t| (now - t).to_std().unwrap_or_default());
    let mut restored: HashMap<String, Window> = HashMap::new();
    let mut keep_latest = |run_id: String, w: Window| {
        if restored.get(&run_id).is_none_or(|cur| window_end(&w) > window_end(cur)) {
            restored.insert(run_id, w);
        }
    };
    for (run_id, at) in replied {
        if let Some(d) = ago(&at) {
            keep_latest(run_id, restored_window(d + WINDOW_MIN, Some(d)));
        }
    }
    for (run_id, at) in compacts {
        if let Some(d) = ago(&at) {
            keep_latest(run_id, restored_window(d, None));
        }
    }
    let mut map = windows().lock().unwrap_or_else(|e| e.into_inner());
    for (run_id, w) in restored {
        if !runs.contains(&run_id) {
            map.insert(run_id, w);
        }
    }
    drop(map);
    Ok(runs.len())
}

/// 巡邏看到保溫回合已經收尾（閒置、沒有回合在飛）：開始倒數寬限。視窗開著不到 [`WINDOW_MIN`] 不關。
/// 視窗與其後的回音期都過了才丟掉記錄（回音期由 [`echo_open`] 即時推算，不需要巡邏接手）。
pub fn settle_window(run_id: &str, idle_and_quiet: bool) {
    let mut m = windows().lock().unwrap_or_else(|e| e.into_inner());
    let Some(w) = m.get_mut(run_id) else { return };
    let now = Instant::now();
    if idle_and_quiet && w.closed.is_none() && now.checked_duration_since(w.opened).is_some_and(|d| d >= WINDOW_MIN) {
        w.closed = Some(now);
    }
    if now >= window_end(w) + WINDOW_ECHO {
        m.remove(run_id);
    }
}

/// 不在 `active` 裡的 run（結束了）不留視窗（`cache_clock::retain_runs` 順手呼叫）。
#[cfg_attr(test, allow(dead_code))]
pub fn retain_runs(active: &[String]) {
    windows().lock().unwrap_or_else(|e| e.into_inner()).retain(|id, _| active.contains(id));
}

/// 這一輪對一顆主力該做什麼。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Step {
    Wait,
    KeepWarm,
    WarmCompact,
}

/// 純規則：錨點是不是熱壓自己的回音（壓縮後 [`WARM_COMPACT_ECHO_SECS`] 內）。是的話這一輪什麼都不做。
pub fn is_warm_compact_echo(anchor: chrono::DateTime<chrono::Utc>, last_compact: Option<chrono::DateTime<chrono::Utc>>) -> bool {
    last_compact.is_some_and(|c| anchor >= c - chrono::Duration::seconds(5) && anchor <= c + chrono::Duration::seconds(WARM_COMPACT_ECHO_SECS))
}

/// claude statusLine 的用量百分比（0–100）：`total_input_tokens`÷`context_window_size`。
/// claude 2.1.336 起 `used_percentage` 以自動壓縮視窗為分母，與 2.1.335 的意義不同，所以不直接用它；缺數字、視窗 ≤ 0，
/// 或 `total_input_tokens` 是舊版的整段 session 累計（算出超過 100）時，改用 `current_usage` 的 input＋cache_creation＋cache_read；
/// 仍不合理才退回 `used_percentage`，而且只有舊版（[`crate::prompt_cache::claude_pct_is_legacy`]）才退回。
pub fn claude_context_pct(status: &serde_json::Value) -> Option<f64> {
    let cw = status.get("context_window")?;
    let fallback = || {
        crate::prompt_cache::claude_pct_is_legacy(status).then(|| cw.get("used_percentage").and_then(serde_json::Value::as_f64)).flatten()
    };
    let size = cw.get("context_window_size").and_then(serde_json::Value::as_f64).filter(|s| *s > 0.0);
    let total = cw.get("total_input_tokens").and_then(serde_json::Value::as_f64);
    let (Some(size), Some(total)) = (size, total) else { return fallback() };
    let in_range = |p: f64| (0.0..=100.0).contains(&p).then_some(p);
    if let Some(p) = in_range(total * 100.0 / size) {
        return Some(p);
    }
    let usage = cw.get("current_usage").and_then(serde_json::Value::as_object);
    let this_turn: f64 = ["input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"]
        .iter()
        .filter_map(|k| usage.and_then(|u| u.get(*k)).and_then(serde_json::Value::as_f64))
        .sum();
    if this_turn <= 0.0 {
        return fallback();
    }
    in_range(this_turn * 100.0 / size).or_else(fallback)
}

/// statusLine 的 `prompt_cache` 推得的 cache 狀態：`(TTL 秒, cache 已過的秒數)`。cache 已涼（`warm` 為假或已過期）回 `(TTL, TTL)`。
/// 沒有 `prompt_cache`、欄位解不開、run 有還原／失效標記，或 statusLine 比最近一次真的活動（`anchor`）還舊（遠端晚到）時回 `None`，沿用推算。
pub fn statusline_cache_age(run: &db::Run, anchor: chrono::DateTime<chrono::Utc>, now: chrono::DateTime<chrono::Utc>) -> Option<(i64, i64)> {
    let status = run.status_json.as_deref()?;
    let raw: serde_json::Value = serde_json::from_str(status).ok()?;
    if raw.get("_agm_resumed_context").is_some() || raw.get("_agm_context_invalidated").is_some() {
        return None;
    }
    let received = cache_clock::statusline_received_at(&run.id).as_deref().and_then(db::parse_ts)?;
    if received < anchor {
        return None;
    }
    let pc = crate::prompt_cache::from_statusline(status);
    let ttl = pc.get("ttl_secs").and_then(serde_json::Value::as_i64).filter(|t| *t > 0)?;
    let expires_at = pc.get("expires_at").and_then(serde_json::Value::as_i64)?;
    let warm = pc.get("warm").and_then(serde_json::Value::as_bool)?;
    let remaining = expires_at - now.timestamp();
    if !warm || remaining <= 0 {
        return Some((ttl, ttl));
    }
    Some((ttl, (ttl - remaining).max(0)))
}

/// claude 的 context token 數，與 [`claude_context_pct`] 同一套來源（`total_input_tokens`，超過視窗時改 `current_usage` 加總）。
/// 沒有 token 數（舊版、剛開的 session）不反推百分比，回 `None`（保守不壓）。
pub fn claude_context_tokens(status: &serde_json::Value) -> Option<f64> {
    let cw = status.get("context_window")?;
    let size = cw.get("context_window_size").and_then(serde_json::Value::as_f64).filter(|s| *s > 0.0)?;
    let in_window = |t: f64| (0.0..=size).contains(&t).then_some(t);
    let total = cw.get("total_input_tokens").and_then(serde_json::Value::as_f64)?;
    if let Some(t) = in_window(total) {
        return Some(t);
    }
    let usage = cw.get("current_usage").and_then(serde_json::Value::as_object);
    let this_turn: f64 = ["input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"]
        .iter()
        .filter_map(|k| usage.and_then(|u| u.get(*k)).and_then(serde_json::Value::as_f64))
        .sum();
    if this_turn <= 0.0 {
        return None;
    }
    in_window(this_turn)
}

/// 這顆 claude／agy run 現在的 context token 數（熱壓門檻用）；其他 kind 與讀不到的回 `None`。
pub fn context_used_tokens_hot(kind: &str, status_json: Option<&str>) -> Option<f64> {
    if !matches!(kind, "claude" | "agy") {
        return None;
    }
    let status: serde_json::Value = serde_json::from_str(status_json?).ok()?;
    if status.get("_agm_resumed_context").is_some() || status.get("_agm_context_invalidated").is_some() {
        return None;
    }
    claude_context_tokens(&status)
}

/// 這顆 run 現在的 context 用量百分比（0–100）。claude 用 [`claude_context_pct`] 從 statusLine 的 `context_window` 算（`runs.status_json`），
/// codex 讀 rollout 最近一筆 `token_count`（[`crate::prompt_cache::codex_context_pct`]）；讀不到回 `None`。
pub fn context_used_pct(kind: &str, run_id: &str, status_json: Option<&str>) -> Option<f64> {
    match kind {
        "claude" => {
            let status: serde_json::Value = serde_json::from_str(status_json?).ok()?;
            if status.get("_agm_resumed_context").is_some() || status.get("_agm_context_invalidated").is_some() {
                return None;
            }
            claude_context_pct(&status)
        }
        "agy" => {
            let status: serde_json::Value = serde_json::from_str(status_json?).ok()?;
            if status.get("_agm_resumed_context").is_some() || status.get("_agm_context_invalidated").is_some() {
                return None;
            }
            status.pointer("/context_window/used_percentage").and_then(serde_json::Value::as_f64).filter(|p| p.is_finite() && *p >= 0.0)
        }
        "codex" => crate::prompt_cache::codex_context_pct(run_id),
        _ => None,
    }
}

/// 熱壓的時機規則。`Anchored`＝角色 policy／bot 覆寫明確設了 `hot_compact_after_min`：照舊從錨點算；
/// `AfterKeep`＝預設（#2324）：保溫之後再過約 58 分。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CompactRule {
    Anchored { after_secs: i64 },
    AfterKeep,
}

/// [`decide_step`] 的輸入。`kept_age_secs`＝距離這個錨點之後最近一次保溫的秒數（沒有保溫成功是 `None`）。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct PlanInputs {
    pub age_secs: i64,
    pub cache_age_secs: i64,
    pub kept_age_secs: Option<i64>,
    pub ttl_secs: i64,
    pub compacted_since_anchor: bool,
    pub context_over: bool,
    pub keep_warm_after_secs: i64,
}

/// 純規則：活動年齡、cache 熱度、保溫與熱壓的條件決定下一步。
/// 保溫只能在 58 分至 TTL 之間送，且這個錨點之後還沒保溫過。熱壓要 cache 剩餘 ≥ [`WARM_COMPACT_TTL_MARGIN_SECS`]、
/// context 超過門檻、這個錨點之後還沒壓縮過：預設（[`CompactRule::AfterKeep`]）在保溫後約 58 分（cache 年齡視窗＝保溫年齡減 2 分到 58 分，
/// 巡邏每 30 秒一次，視窗寬 2 分才接得上）；[`CompactRule::Anchored`] 在活動年齡達到設定的分鐘數時（照舊）。
pub fn decide_step(i: PlanInputs, rule: CompactRule) -> Step {
    let cache_hot = i.cache_age_secs <= i.ttl_secs - WARM_COMPACT_TTL_MARGIN_SECS;
    let keep = i.kept_age_secs.is_none()
        && i.age_secs >= i.keep_warm_after_secs
        && i.age_secs < i.ttl_secs
        && i.cache_age_secs < i.ttl_secs;
    match rule {
        CompactRule::Anchored { after_secs } if i.age_secs >= after_secs => {
            if !i.compacted_since_anchor && cache_hot && i.context_over {
                Step::WarmCompact
            } else {
                Step::Wait
            }
        }
        CompactRule::Anchored { .. } => {
            if keep {
                Step::KeepWarm
            } else {
                Step::Wait
            }
        }
        CompactRule::AfterKeep => {
            let due = i.keep_warm_after_secs.min(i.ttl_secs - WARM_COMPACT_TTL_MARGIN_SECS);
            let in_window = i.kept_age_secs.is_some_and(|k| k >= due - WARM_COMPACT_TTL_MARGIN_SECS && k <= due);
            if in_window && cache_hot && !i.compacted_since_anchor && i.context_over {
                Step::WarmCompact
            } else if keep {
                Step::KeepWarm
            } else {
                Step::Wait
            }
        }
    }
}

/// 純規則：「不用保溫」（冰凍）的主力不保溫，只在 cache 快到期時壓一次：cache 年齡進入到期前 [`FROZEN_COMPACT_LEAD_SECS`]、
/// 還留 [`WARM_COMPACT_TTL_MARGIN_SECS`] 餘裕、這個錨點之後還沒壓過、context 用量超過熱壓門檻。TTL 太短（不到兩倍提前量）不壓。
pub fn decide_frozen(cache_age_secs: i64, ttl_secs: i64, compacted_since_anchor: bool, context_pct: Option<f64>, min_context_pct: f64) -> Step {
    if ttl_secs >= 2 * FROZEN_COMPACT_LEAD_SECS
        && !compacted_since_anchor
        && cache_age_secs >= ttl_secs - FROZEN_COMPACT_LEAD_SECS
        && cache_age_secs < ttl_secs - WARM_COMPACT_TTL_MARGIN_SECS
        && context_pct.is_some_and(|p| p > min_context_pct)
    {
        Step::WarmCompact
    } else {
        Step::Wait
    }
}

/// 純規則：這顆 run 現在能不能被碰。`blocked`／`working`／`unknown` 一律不送。
pub fn eligible(kind: &str, is_primary: bool, run_state: &str, agent_status: &str, in_flight: bool, queued: bool) -> bool {
    is_primary && matches!(kind, "claude" | "agy") && run_state == "running" && agent_status == "idle" && !in_flight && !queued
}

/// 保溫回合的 `client_request_id`：同一個錨點只有一個。
pub fn keep_warm_crid(anchor: &str) -> String {
    format!("{KEEP_WARM_CRID_PREFIX}{anchor}")
}

/// 一次判斷的結果：下一步與它所依據的錨點（最後一次真的活動）。
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Plan {
    pub step: Step,
    pub anchor: String,
    pub age_secs: i64,
}

async fn latest(db: &DbContext<SqlitePool>, sql: &str, bot_id: &str) -> anyhow::Result<Option<chrono::DateTime<chrono::Utc>>> {
    let at: Option<String> = sqlx::query_scalar(sql).bind(bot_id).fetch_one(db.pool()).await?;
    Ok(at.as_deref().and_then(db::parse_ts))
}

/// 最後一次**真的**活動（錨點，[`cache_clock::derive`]）與最近回合。計畫與跳過狀態收斂共用。
async fn anchor_of(
    db: &DbContext<SqlitePool>,
    bot: &db::Bot,
    run: &db::Run,
    now: chrono::DateTime<chrono::Utc>,
) -> anyhow::Result<(Option<String>, Option<cache_clock::LastTurn>)> {
    let last_turn = cache_clock::last_turn_for_bot(db.pool(), &bot.id).await?;
    let line = cache_clock::statusline_at(&run.id);
    let anchor = cache_clock::derive(
        &bot.kind,
        Some(&run.agent_status),
        run.agent_status_since.as_deref(),
        last_turn.as_ref(),
        line.as_deref(),
        &db::iso_at(now),
    );
    Ok((anchor, last_turn))
}

/// 「不用保溫」按下的時間；沒按（或已恢復）是 `None`。存在 `keep_warm_skip` 表，daemon 重啟不忘。
pub async fn skip_since(pool: &sqlx::SqlitePool, bot_id: &str) -> anyhow::Result<Option<chrono::DateTime<chrono::Utc>>> {
    let at: Option<String> = sqlx::query_scalar("SELECT since FROM keep_warm_skip WHERE bot_id = ?").bind(bot_id).fetch_optional(pool).await?;
    Ok(at.as_deref().and_then(db::parse_ts))
}

/// 設定／取消「不用保溫」。回傳狀態是否真的變了（再按同一個值是 no-op，不廣播）。
pub async fn set_skip(pool: &sqlx::SqlitePool, bot_id: &str, skip: bool) -> anyhow::Result<bool> {
    let n = if skip {
        sqlx::query("INSERT INTO keep_warm_skip (bot_id, since) VALUES (?, ?) ON CONFLICT(bot_id) DO NOTHING")
            .bind(bot_id)
            .bind(db::now())
            .execute(pool)
            .await?
            .rows_affected()
    } else {
        sqlx::query("DELETE FROM keep_warm_skip WHERE bot_id = ?").bind(bot_id).execute(pool).await?.rows_affected()
    };
    Ok(n > 0)
}

/// 真的活動（錨點晚於按下的時間）→ 自動恢復保溫並廣播。保溫／熱壓自己造成的活動（視窗開著）不算。
pub async fn settle_skip_with<E: EventSink>(db: &DbContext<SqlitePool>, events: &E, bot: &db::Bot, run: &db::Run, now: chrono::DateTime<chrono::Utc>) {
    let Ok(Some(since)) = skip_since(db.pool(), &bot.id).await else { return };
    if window_open(&run.id) {
        return;
    }
    let Ok((Some(anchor), _)) = anchor_of(db, bot, run, now).await else { return };
    let Some(anchor_t) = db::parse_ts(&anchor) else { return };
    if is_warm_compact_echo(anchor_t, last_warm_compact_at(db.pool(), &bot.id).await.ok().flatten()) {
        return;
    }
    if anchor_t > since {
        clear_skip_with(db, events, &bot.id).await;
    }
}

async fn clear_skip_with<E: EventSink>(db: &DbContext<SqlitePool>, events: &E, bot_id: &str) {
    match set_skip(db.pool(), bot_id, false).await {
        Ok(true) => {
            if let Err(e) = events.bot_status_changed(bot_id).await {
                tracing::warn!(bot_id, error = ?e, "keep-warm skip: could not publish status after activity");
            }
        }
        Ok(false) => {}
        Err(e) => tracing::warn!(bot_id, error = ?e, "keep-warm skip: could not clear after activity"),
    }
}

/// 送 prompt 的入口呼叫：不是保溫本身的 prompt＝使用者或 bot 的新回合，就是真的活動，立刻恢復保溫（不等巡邏）。
/// 保溫回覆旗標（`keep_warm_replied_at`）不用清：它從回合紀錄推算，新回合一出現就是 `null`，下一次 `bot_status` 帶出去。
pub async fn note_prompt(app: &(impl crate::capabilities::Db + crate::capabilities::Emit + crate::capabilities::BotStatusEmit), bot_id: &str, client_request_id: &str) {
    if !cache_clock::is_keep_warm_crid(client_request_id) {
        let db = DbContext::new(app.db().clone());
        match set_skip(db.pool(), bot_id, false).await {
            Ok(true) => {
                app.emit_bot_status(bot_id).await;
            }
            Ok(false) => {}
            Err(e) => tracing::warn!(bot_id, error = ?e, "keep-warm skip: could not clear after activity"),
        }
    }
}

/// `POST /api/bots/{id}/keep-warm/skip`（使用者專用）body `{"skip": bool}` → `{"keep_warm_skip": bool}`。
/// 只有主力的 claude 有保溫；其他回 400 `not_primary`。
pub async fn skip_route(app: &(impl crate::capabilities::Db + crate::capabilities::Emit + crate::capabilities::BotStatusEmit), bot_id: &str, skip: bool) -> Result<bool, crate::lc_error::LcError> {
    use crate::lc_error::LcError;
    let db = DbContext::new(app.db().clone());
    let bot = db::bot(db.pool(), bot_id)
        .await
        .map_err(|e| LcError::Upstream(e.to_string()))?
        .filter(|b| b.deleted_at.is_none())
        .ok_or_else(|| LcError::NotFound("bot".into()))?;
    if bot.is_primary == 0 || bot.kind != "claude" || cache_clock::ttl_secs(&bot.kind).is_none() {
        return Err(LcError::BadValue(serde_json::json!({
            "error": "not_primary",
            "message": "keep-warm only applies to a primary claude bot",
        })));
    }
    if set_skip(db.pool(), bot_id, skip).await.map_err(|e| LcError::Upstream(e.to_string()))? {
        app.emit_bot_status(bot_id).await;
    }
    Ok(skip)
}

/// 熱壓的聊天室說明（`WARM_COMPACT_NOTE_PREFIX` 開頭）。
pub fn warm_compact_note(age_min: i64) -> String {
    format!("{WARM_COMPACT_NOTE_PREFIX}cache 年齡已 {age_min} 分鐘，自動送出 /compact（熱壓）")
}

/// 送 `/compact` 之前先 claim 這個錨點。回 `true`＝這一輪可以送；`false`＝已經 claim／做過了，什麼都不要送。
pub async fn claim_warm_compact(pool: &SqlitePool, bot_id: &str, anchor: &str, run_id: &str, age_min: i64) -> anyhow::Result<bool> {
    let n = sqlx::query(
        "INSERT INTO primary_cache_actions (bot_id, anchor, kind, run_id, status, age_min, claimed_at)
         VALUES (?, ?, 'warm_compact', ?, 'claimed', ?, ?) ON CONFLICT(bot_id, anchor, kind) DO NOTHING",
    )
    .bind(bot_id)
    .bind(anchor)
    .bind(run_id)
    .bind(age_min)
    .bind(db::now())
    .execute(pool)
    .await?
    .rows_affected();
    Ok(n == 1)
}

/// `/compact` 已送出：收據定案。
pub async fn settle_warm_compact(pool: &SqlitePool, bot_id: &str, anchor: &str) -> anyhow::Result<()> {
    sqlx::query("UPDATE primary_cache_actions SET status = 'done', done_at = ? WHERE bot_id = ? AND anchor = ? AND kind = 'warm_compact'")
        .bind(db::now())
        .bind(bot_id)
        .bind(anchor)
        .execute(pool)
        .await?;
    Ok(())
}

/// 確定**沒打字**（鎖內前置檢查就擋下）時撤回 claim，下一輪可依新狀態重判。已定案（`done`）的不動。
pub async fn release_warm_compact(pool: &SqlitePool, bot_id: &str, anchor: &str) -> anyhow::Result<()> {
    sqlx::query("DELETE FROM primary_cache_actions WHERE bot_id = ? AND anchor = ? AND kind = 'warm_compact' AND status = 'claimed'")
        .bind(bot_id)
        .bind(anchor)
        .execute(pool)
        .await?;
    Ok(())
}

/// 這顆 bot 最近一次熱壓（claim 或定案）的時間；沒有收據是 `None`。
pub async fn last_warm_compact_at(pool: &SqlitePool, bot_id: &str) -> anyhow::Result<Option<chrono::DateTime<chrono::Utc>>> {
    let at: Option<String> = sqlx::query_scalar(
        "SELECT MAX(COALESCE(done_at, claimed_at)) FROM primary_cache_actions WHERE bot_id = ? AND kind = 'warm_compact'",
    )
    .bind(bot_id)
    .fetch_one(pool)
    .await?;
    Ok(at.as_deref().and_then(db::parse_ts))
}

async fn mark_note_written(pool: &SqlitePool, bot_id: &str, anchor: &str) -> anyhow::Result<()> {
    sqlx::query("UPDATE primary_cache_actions SET note_written = 1 WHERE bot_id = ? AND anchor = ? AND kind = 'warm_compact'")
        .bind(bot_id)
        .bind(anchor)
        .execute(pool)
        .await?;
    Ok(())
}

/// 熱壓 system note 的唯一冪等標識（天然鍵 / CRID）。
pub fn warm_compact_note_id(bot_id: &str, anchor: &str) -> String {
    format!("warm-compact:{bot_id}:{anchor}")
}

/// 檢查該收據對應的熱壓說明是否已存在（已寫入或 crash 前已存下）。
async fn has_warm_compact_note(pool: &SqlitePool, bot_id: &str, anchor: &str, age_min: i64) -> anyhow::Result<bool> {
    let note = warm_compact_note(age_min);
    let key = warm_compact_note_id(bot_id, anchor);
    let exists: bool = sqlx::query_scalar(
        "SELECT EXISTS(
            SELECT 1 FROM messages m JOIN conversations c ON c.id = m.conversation_id
            WHERE c.bot_id = ? AND m.role = 'system'
              AND (m.id = ? OR (m.content = ? AND m.created_at >= ?))
        )",
    )
    .bind(bot_id)
    .bind(&key)
    .bind(&note)
    .bind(anchor)
    .fetch_one(pool)
    .await?;
    Ok(exists)
}

/// 寫入熱壓說明（reconcile）：若已存在直接標記 note_written，不二次寫入；否則帶 stable natural key 寫入。
async fn write_warm_compact_note<M: SystemMessageWriter>(
    db: &DbContext<SqlitePool>,
    messages: &M,
    bot: &db::Bot,
    anchor: &str,
    age_min: i64,
) {
    match has_warm_compact_note(db.pool(), &bot.id, anchor, age_min).await {
        Ok(true) => {
            if let Err(e) = mark_note_written(db.pool(), &bot.id, anchor).await {
                tracing::warn!(bot = %bot.name, error = %format!("{e:#}"), "primary keep-warm: could not mark existing compaction note written");
            }
            return;
        }
        Ok(false) => {}
        Err(e) => {
            tracing::warn!(bot = %bot.name, error = %format!("{e:#}"), "primary keep-warm: could not check if compaction note exists; proceeding to write");
        }
    }

    let note = warm_compact_note(age_min);
    let key = warm_compact_note_id(&bot.id, anchor);
    match messages.append_system_message_idempotent(bot.id.clone(), note, Some(key)).await {
        Ok(_) => {
            if let Err(e) = mark_note_written(db.pool(), &bot.id, anchor).await {
                tracing::warn!(bot = %bot.name, error = %format!("{e:#}"), "primary keep-warm: could not mark the compaction note written");
            }
        }
        Err(e) => tracing::warn!(bot = %bot.name, error = ?e, "primary keep-warm: compaction note still not written; will retry"),
    }
}

/// 壓縮已送出、聊天室說明沒寫成的收據（`done` 且 `note_written = 0`）補寫一次說明；成功才設 1。不再 compact。
async fn retry_pending_notes<M: SystemMessageWriter>(db: &DbContext<SqlitePool>, messages: &M, bot: &db::Bot) {
    let rows: Vec<(String, i64)> = match sqlx::query_as(
        "SELECT anchor, age_min FROM primary_cache_actions
          WHERE bot_id = ? AND kind = 'warm_compact' AND status = 'done' AND note_written = 0 ORDER BY claimed_at",
    )
    .bind(&bot.id)
    .fetch_all(db.pool())
    .await
    {
        Ok(r) => r,
        Err(e) => {
            tracing::warn!(bot = %bot.name, error = %format!("{e:#}"), "primary keep-warm: could not read pending compaction notes");
            return;
        }
    };
    for (anchor, age_min) in rows {
        write_warm_compact_note(db, messages, bot, &anchor, age_min).await;
    }
}

pub fn context_used_tokens(status_json: Option<&str>) -> Option<u32> {
    let status: serde_json::Value = serde_json::from_str(status_json?).ok()?;
    let n = status.pointer("/context_window/total_input_tokens")?.as_i64()?;
    u32::try_from(n).ok().filter(|&n| n > 0)
}

async fn plan_agy_context_compact(
    db: &DbContext<SqlitePool>,
    bot: &db::Bot,
    run: &db::Run,
    eff: &crate::runtime_policy::Effective,
    in_flight: bool,
    queued: bool,
) -> anyhow::Result<Option<Plan>> {
    if bot.kind != "agy" || run.state != "running" || run.agent_status != "idle" || in_flight || queued {
        return Ok(None);
    }
    let Some(limit) = eff.context_tokens.filter(|&n| n > 0) else { return Ok(None) };
    let Some(used) = context_used_tokens(run.status_json.as_deref()) else { return Ok(None) };
    if used < limit {
        return Ok(None);
    }
    let last_turn: Option<String> = sqlx::query_scalar(&format!(
        "SELECT id FROM turns WHERE run_id = ? AND status IN ('completed','completed_fallback')
           AND (client_request_id IS NULL OR NOT {})
           AND COALESCE(prompt_text, '') <> '' AND prompt_text NOT LIKE '/compact%'
           ORDER BY created_at DESC, rowid DESC LIMIT 1",
        cache_clock::keep_warm_crid_sql("client_request_id")
    ))
    .bind(&run.id)
    .fetch_optional(db.pool())
    .await?;
    let anchor = format!("agy-ctx:{}:{}", run.id, last_turn.as_deref().unwrap_or(&run.id));
    let done: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM primary_cache_actions WHERE bot_id = ? AND anchor = ? AND kind = 'warm_compact')",
    )
    .bind(&bot.id)
    .bind(&anchor)
    .fetch_one(db.pool())
    .await?;
    if done {
        return Ok(Some(Plan { step: Step::Wait, anchor, age_secs: 0 }));
    }
    Ok(Some(Plan { step: Step::WarmCompact, anchor, age_secs: 0 }))
}

/// 判斷這顆主力現在要不要動。`None`＝不對象（不是主力、忙著、沒有任何活動紀錄…）。只讀，不送任何東西。
async fn plan_with_db(db: &DbContext<SqlitePool>, bot: &db::Bot, run: &db::Run, now: chrono::DateTime<chrono::Utc>) -> anyhow::Result<Option<Plan>> {
    let in_flight = db::in_flight_turn(db.pool(), &run.id).await?.is_some();
    let queued = db::queued_turn_for_bot(db.pool(), &bot.id).await?.is_some();
    let eff = effective_runtime(db, bot).await?;
    if bot.kind == "agy" {
        if let Some(overflow) = plan_agy_context_compact(db, bot, run, &eff, in_flight, queued).await? {
            return Ok(Some(overflow));
        }
    }
    let tuning = eff.keep_warm_tuning(KEEP_WARM_AFTER_SECS);
    let target = tuning.enabled.unwrap_or(bot.is_primary != 0);
    if !eligible(&bot.kind, target, &run.state, &run.agent_status, in_flight, queued) {
        return Ok(None);
    }
    let (anchor, last_turn) = anchor_of(db, bot, run, now).await?;
    let Some(anchor) = anchor else { return Ok(None) };
    let Some(anchor_t) = db::parse_ts(&anchor) else { return Ok(None) };
    if cache_clock::compacted_since(Some(&anchor), last_turn.as_ref()) {
        return Ok(Some(Plan { step: Step::Wait, age_secs: (now - anchor_t).num_seconds(), anchor }));
    }
    let frozen = skip_since(db.pool(), &bot.id).await?.is_some_and(|since| anchor_t <= since);
    let age_secs = (now - anchor_t).num_seconds();
    let first_look_secs = if frozen {
        cache_clock::ttl_secs(&bot.kind).map_or(i64::MAX, |ttl| ttl - FROZEN_COMPACT_LEAD_SECS)
    } else {
        tuning.keep_warm_after_secs
    };
    if age_secs < first_look_secs {
        return Ok(None);
    }
    if !matches!(bot.kind.as_str(), "claude" | "agy") || (frozen && bot.kind == "agy") {
        return Ok(None);
    }
    let Some(inferred_ttl_secs) = cache_clock::ttl_secs(&bot.kind) else { return Ok(None) };
    let (cache_ttl_secs, cache_age_secs) = match statusline_cache_age(run, anchor_t, now) {
        Some(from_statusline) => from_statusline,
        None => {
            let cache_kept_warm_at = last_turn.as_ref().and_then(|turn| turn.kept_warm_at.as_deref()).and_then(db::parse_ts);
            let cache_warm_at = cache_kept_warm_at.map_or(anchor_t, |kept_at| kept_at.max(anchor_t));
            (inferred_ttl_secs, (now - cache_warm_at).num_seconds())
        }
    };
    if cache_ttl_secs < KEEP_WARM_AFTER_SECS {
        return Ok(None);
    }
    let kept = latest(
        db,
        &format!(
            "SELECT MAX(t.created_at) FROM turns t JOIN conversations c ON c.id = t.conversation_id
              WHERE c.bot_id = ? AND {}",
            cache_clock::keep_warm_crid_sql("t.client_request_id")
        ),
        &bot.id,
    )
    .await?
    .is_some_and(|t| t > anchor_t);
    let last_note = latest(
        db,
        &format!(
            "SELECT MAX(m.created_at) FROM messages m JOIN conversations c ON c.id = m.conversation_id
              WHERE c.bot_id = ? AND m.role = 'system' AND {}",
            cache_clock::warm_compact_note_sql("m.content")
        ),
        &bot.id,
    )
    .await?;
    let last_compact = last_note.max(last_warm_compact_at(db.pool(), &bot.id).await?);
    if is_warm_compact_echo(anchor_t, last_compact) {
        return Ok(None);
    }
    let compacted = last_compact.is_some_and(|t| t > anchor_t);
    let context_pct = context_used_pct(&bot.kind, &run.id, run.status_json.as_deref());
    if frozen {
        let min_context_pct = tuning.min_context_pct.or(warm_compact_min_context_pct(&bot.kind)).unwrap_or(f64::INFINITY);
        return Ok(Some(Plan { step: decide_frozen(cache_age_secs, cache_ttl_secs, compacted, context_pct, min_context_pct), anchor, age_secs }));
    }
    let context_over = match tuning.min_context_pct {
        Some(p) => context_pct.is_some_and(|x| x > p),
        None => context_used_tokens_hot(&bot.kind, run.status_json.as_deref()).is_some_and(|t| t >= HOT_COMPACT_MIN_TOKENS_CLAUDE),
    };
    let kept_age_secs = if kept { last_turn.as_ref().and_then(|t| t.kept_warm_at.as_deref()).and_then(db::parse_ts).map(|k| (now - k).num_seconds()) } else { None };
    let rule = match tuning.warm_compact_after_secs {
        Some(after_secs) => CompactRule::Anchored { after_secs },
        None => CompactRule::AfterKeep,
    };
    let inputs = PlanInputs {
        age_secs,
        cache_age_secs,
        kept_age_secs,
        ttl_secs: cache_ttl_secs,
        compacted_since_anchor: compacted,
        context_over,
        keep_warm_after_secs: tuning.keep_warm_after_secs,
    };
    Ok(Some(Plan { step: decide_step(inputs, rule), anchor, age_secs }))
}

/// 這顆 bot 生效的執行期設定：bot 覆寫（`bots.runtime_override_json`）＞ 它角色在專案的 policy（`projects.role_policy_json`）＞ kind 預設（agy 400k）。
/// 讀不懂的 JSON 一律當沒設（不因此誤開保溫）。
pub async fn effective_runtime(db: &DbContext<SqlitePool>, bot: &db::Bot) -> anyhow::Result<crate::runtime_policy::Effective> {
    use crate::runtime_policy::{effective, RuntimeSettings};
    let ov: Option<RuntimeSettings> = bot.runtime_override_json.as_deref().and_then(|s| serde_json::from_str(s).ok());
    let role: Option<RuntimeSettings> = match (db::project(db.pool(), &bot.project_id).await?, bot.role.as_deref()) {
        (Some(p), Some(role)) => p.role_policy().get(role).and_then(|v| serde_json::from_value(v.clone()).ok()),
        _ => None,
    };
    let is_share = db::is_share_bot(db.pool(), &bot.id).await.unwrap_or(false);
    Ok(crate::runtime_policy::effective_for_bot(&bot.kind, is_share, ov.as_ref(), role.as_ref()))
}

#[cfg(any(test, feature = "test-hooks"))]
pub async fn plan(app: &impl crate::capabilities::Db, bot: &db::Bot, run: &db::Run, now: chrono::DateTime<chrono::Utc>) -> anyhow::Result<Option<Plan>> {
    plan_with_db(&DbContext::new(app.db().clone()), bot, run, now).await
}

/// 照計畫做一步。送不出去（忙著、被擋）只記 log；下一輪重試仍須符合 cache 熱度條件。
/// 計畫綁的是 `run`：送出時帶 `expected_run_id`，bot 鎖內 active run 已換掉就不送（#872）。
async fn act<T: TurnControl, M: SystemMessageWriter>(db: &DbContext<SqlitePool>, turns: &T, messages: &M, bot: &db::Bot, run: &db::Run, plan: &Plan) {
    match plan.step {
        Step::Wait => {}
        Step::KeepWarm => {
            open_window(&run.id);
            match turns.send_prompt(PromptRequest {
                bot_id: bot.id.clone(),
                text: KEEP_WARM_TEXT.to_string(),
                client_request_id: Some(keep_warm_crid(&plan.anchor)),
                expected_run_id: Some(run.id.clone()),
            }).await {
                Ok(turn_id) => tracing::info!(bot = %bot.name, turn = %turn_id, age_min = plan.age_secs / 60,
                                          "primary keep-warm: sent {KEEP_WARM_TEXT:?}"),
                Err(e) => {
                    drop_window(&run.id);
                    tracing::info!(bot = %bot.name, error = ?e, "primary keep-warm not sent this round; will retry");
                }
            }
        }
        Step::WarmCompact => {
            let age_min = plan.age_secs / 60;
            let write_note = bot.kind == "claude" || (bot.kind == "agy" && !plan.anchor.starts_with("agy-ctx:"));
            match claim_warm_compact(db.pool(), &bot.id, &plan.anchor, &run.id, age_min).await {
                Ok(true) => {}
                Ok(false) => return,
                Err(e) => {
                    tracing::warn!(bot = %bot.name, error = %format!("{e:#}"), "primary cache compaction: could not claim the anchor; not sent");
                    return;
                }
            }
            if !write_note {
                let _ = mark_note_written(db.pool(), &bot.id, &plan.anchor).await;
            }
            open_window(&run.id);
            match turns.compact_bot(bot.id.clone(), Some(run.id.clone())).await {
                Ok(()) => {
                    tracing::info!(bot = %bot.name, age_min, "primary cache age reached the limit: sent /compact");
                    if let Err(e) = settle_warm_compact(db.pool(), &bot.id, &plan.anchor).await {
                        tracing::warn!(bot = %bot.name, error = %format!("{e:#}"), "could not settle the compaction receipt; the claim still blocks a resend");
                    }
                    if write_note {
                        write_warm_compact_note(db, messages, bot, &plan.anchor, age_min).await;
                    }
                }
                Err(e @ (TurnError::Busy(_) | TurnError::BotNotFound(_) | TurnError::InvalidRequest(_) | TurnError::QuotaBlocked(_))) => {
                    drop_window(&run.id);
                    if let Err(re) = release_warm_compact(db.pool(), &bot.id, &plan.anchor).await {
                        tracing::warn!(bot = %bot.name, error = %format!("{re:#}"), "could not release the compaction claim");
                    }
                    tracing::info!(bot = %bot.name, error = ?e, "primary cache compaction not sent this round; will retry");
                }
                Err(e) => {
                    drop_window(&run.id);
                    tracing::warn!(bot = %bot.name, error = ?e, "primary cache compaction: result unknown; not retrying this anchor");
                }
            }
        }
    }
}

/// 巡一輪。序列處理（每顆都要拿 per-bot 鎖）。
pub async fn sweep_with<T: TurnControl, M: SystemMessageWriter, E: EventSink, C: Clock>(
    db: &DbContext<SqlitePool>,
    turns: &T,
    messages: &M,
    events: &E,
    clock: &C,
    shutdown: &tokio_util::sync::CancellationToken,
) {
    let runs = match db::all_active_runs(db.pool()).await {
        Ok(r) => r,
        Err(e) => {
            tracing::warn!(error = %e, "primary keep-warm: could not list active runs");
            return;
        }
    };
    let now = chrono::DateTime::<chrono::Utc>::from_timestamp_millis(clock.now_unix_ms()).unwrap_or_else(chrono::Utc::now);
    for run in runs.into_iter().filter(|r| r.state == "running") {
        if shutdown.is_cancelled() {
            return;
        }
        let bot = match db::bot(db.pool(), &run.bot_id).await {
            Ok(Some(b)) if b.deleted_at.is_none() && (b.is_primary != 0 || b.kind == "agy" || b.runtime_override_json.is_some() || b.role.is_some()) => b,
            _ => continue,
        };
        if windows().lock().unwrap_or_else(|e| e.into_inner()).contains_key(&run.id) {
            let quiet = run.agent_status == "idle" && db::in_flight_turn(db.pool(), &run.id).await.ok().flatten().is_none();
            settle_window(&run.id, quiet);
        }
        if bot.kind == "claude" {
            settle_skip_with(db, events, &bot, &run, now).await;
            retry_pending_notes(db, messages, &bot).await;
        }
        match plan_with_db(db, &bot, &run, now).await {
            Ok(Some(p)) if p.step != Step::Wait => act(db, turns, messages, &bot, &run, &p).await,
            Ok(_) => {}
            Err(e) => tracing::warn!(bot = %bot.name, error = %format!("{e:#}"), "primary keep-warm: could not read this bot's state"),
        }
    }
}
