//! `run.prompt_cache`：輸入框上方「送出的代價」提示用的精簡欄位（SPEC §6.5j、UI-DECISIONS）。
//!
//! 只做 claude 與 codex（grok 不帶、不畫）：
//! * claude：statusLine 的 `prompt_cache`（≥ 2.1.289）與 `context_window`，從 `runs.status_json` 挑精簡欄位，**不外送原文**；
//!   `source:"statusline"`。沒有這塊（舊版 claude）＝`null`，網頁退回 `last_api_at`＋`cache_ttl_secs` 推算。
//! * codex：沒有 statusLine，改讀它的 rollout（`$CODEX_HOME/sessions/YYYY/MM/DD/rollout-*-<session>.jsonl`）最近一筆
//!   `event_msg`／`token_count` 的 `info`：`last_token_usage.input_tokens`（＝這次請求讀進去的整段 context）、
//!   `cached_input_tokens`、`model_context_window`（推算，`source:"rollout_estimate"`）。codex 的 cache 不因閒置冷掉
//!   （[`cache_clock::ttl_secs`] 為 `None`）：`warm` 一直是 `true`、`expires_at` 為 `null`。`recache_tokens_if_cold` 用 `input_tokens` 近似。
//!
//! 檔案只讀新增的部分：記住每個 run 的路徑與位移，下一輪只讀位移之後的整行；第一次（沒位移）只讀檔尾
//! [`TAIL_BYTES`]，檔尾裡沒有 `token_count` 才往前多找 [`BACKWARD_BYTES`]。herdr 開的 codex child 沒有 `native_session_id`，
//! 由巡邏改用 herdr 綁在 agent 上的 session 找 rollout。遠端 codex（host 不是本機）改經 host 通道增量讀，每 run [`REMOTE_EVERY`] 一次（[`refresh_remote`]）。
//! 記憶體帳，daemon 重啟後第一輪重讀檔尾即可補回；run 結束由巡邏清掉（[`retain_runs`]）。

use crate::db;
use am_ports::{CodexRolloutAccess, DbContext, EventSink, RemoteRollout};
use serde_json::{json, Value};
use sqlx::SqlitePool;
use std::collections::{HashMap, HashSet};
use std::future::Future;
use std::io::{Read, Seek, SeekFrom};
use std::path::{Path, PathBuf};
use std::sync::{Mutex, OnceLock};
use std::time::{Duration, Instant};

/// 遠端 codex 的 rollout 最多每這麼久讀一次（每 run）；讀失敗也等到下一個間隔，不在每輪巡邏打 host。
pub const REMOTE_EVERY: Duration = Duration::from_secs(20);

/// 遠端檔尾找不到 `token_count` 時往前補到這麼多（每個 session 只試一次）：同本機 [`BACKWARD_BYTES`] 的精神，但遠端傳輸量有上限。
pub const REMOTE_BACKWARD_BYTES: u64 = 8 * 1024 * 1024;

/// 第一次（或一輪新增太多）時只讀檔尾這麼多；rollout 一輪 token_count 約幾 KB，256 KB 足夠找到最後一筆。
pub const TAIL_BYTES: u64 = 256 * 1024;

/// rollout 一筆 `token_count` 取用的欄位。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct CodexUsage {
    /// 事件時間（epoch 毫秒）。
    pub at_ms: i64,
    pub input: i64,
    pub cached: i64,
    pub window: i64,
}

/// rollout 一筆 `token_count` 的 `total_token_usage`（該 session 累計）。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct CodexTotalUsage {
    pub input: i64,
    pub cached: i64,
    pub output: i64,
}

#[derive(Debug, Default)]
pub struct Entry {
    session_id: String,
    path: Option<PathBuf>,
    offset: u64,
    usage: Option<CodexUsage>,
    total: Option<CodexTotalUsage>,
    /// 遠端 run 上次打 host 的時間（[`REMOTE_EVERY`] 節流）。位移與本機共用 `offset`，只放記憶體。
    remote_at: Option<Instant>,
    /// 這個 session 是否已經試過往前補（[`REMOTE_BACKWARD_BYTES`]）。試過就不再試，失敗也不逐輪重傳。
    remote_wide_tried: bool,
}

#[cfg(feature = "test-hooks")]
#[doc(hidden)]
pub fn entry_for_test(session_id: Option<&str>, usage: Option<CodexUsage>) -> Entry {
    Entry { session_id: session_id.unwrap_or_default().to_string(), usage, ..Entry::default() }
}

/// 測試用：把遠端 run 上次讀取的時間往回撥 [`REMOTE_EVERY`]（等同過了節流間隔）。
#[cfg(feature = "test-hooks")]
#[doc(hidden)]
pub fn age_remote_for_test(run: &str) {
    if let Some(e) = store().lock().unwrap_or_else(|e| e.into_inner()).get_mut(run) {
        e.remote_at = e.remote_at.map(|at| at - REMOTE_EVERY);
    }
}

/// 測試用：這個 run 目前的位移與 context 讀數（input tokens）。
#[cfg(feature = "test-hooks")]
#[doc(hidden)]
pub fn remote_state_for_test(run: &str) -> Option<(u64, Option<i64>)> {
    store().lock().unwrap_or_else(|e| e.into_inner()).get(run).map(|e| (e.offset, e.usage.map(|u| u.input)))
}

pub fn store() -> &'static Mutex<HashMap<String, Entry>> {
    static S: OnceLock<Mutex<HashMap<String, Entry>>> = OnceLock::new();
    S.get_or_init(Default::default)
}

/// 不在 `active` 裡的 run（結束了）不留記錄。
#[cfg_attr(test, allow(dead_code))]
pub fn retain_runs(active: &[String]) {
    store().lock().unwrap_or_else(|e| e.into_inner()).retain(|id, _| active.contains(id));
}

/// rollout 的一行；不是 `token_count`、`info` 是 null（開頭常見）、缺欄位都回 `None`。
pub fn parse_token_count_with_total(line: &str) -> Option<(CodexUsage, Option<CodexTotalUsage>)> {
    if !line.contains("\"token_count\"") {
        return None;
    }
    let v: Value = serde_json::from_str(line).ok()?;
    if v.get("type")?.as_str()? != "event_msg" || v.pointer("/payload/type")?.as_str()? != "token_count" {
        return None;
    }
    let info = v.pointer("/payload/info")?;
    let last = info.get("last_token_usage")?;
    let input = last.get("input_tokens")?.as_i64()?;
    let cached = last.get("cached_input_tokens").and_then(Value::as_i64).unwrap_or(0);
    let window = info.get("model_context_window")?.as_i64()?;
    let at_ms = db::parse_ts(v.get("timestamp")?.as_str()?)?.timestamp_millis();
    let total = info.get("total_token_usage").and_then(|t| {
        let total_in = t.get("input_tokens")?.as_i64()?;
        let total_cached = t.get("cached_input_tokens").and_then(Value::as_i64).unwrap_or(0);
        let total_out = t.get("output_tokens").and_then(Value::as_i64).unwrap_or(0);
        Some(CodexTotalUsage { input: total_in, cached: total_cached, output: total_out })
    });
    Some((CodexUsage { at_ms, input, cached, window }, total))
}

pub fn parse_token_count(line: &str) -> Option<CodexUsage> {
    parse_token_count_with_total(line).map(|(u, _)| u)
}

/// 一段（整行）rollout 文字裡最後一筆 `token_count`。
pub fn last_token_count(text: &str) -> Option<CodexUsage> {
    text.lines().rev().find_map(parse_token_count)
}

pub fn last_token_count_with_total(text: &str) -> Option<(CodexUsage, Option<CodexTotalUsage>)> {
    text.lines().rev().find_map(parse_token_count_with_total)
}

/// 讀 `path` 從 `offset` 起新增的**整行**：回 `(文字, 新位移)`。
/// 檔案縮小（被截斷／換檔）從頭來；沒位移或新增超過 [`TAIL_BYTES`] 只取檔尾（從下一個換行起，不吃半行）；
/// 結尾還沒寫完的半行不讀、位移停在它前面。
pub fn read_new(path: &Path, offset: u64) -> std::io::Result<(String, u64)> {
    let mut f = std::fs::File::open(path)?;
    let len = f.metadata()?.len();
    let offset = if len < offset { 0 } else { offset };
    if len == offset {
        return Ok((String::new(), offset));
    }
    let (start, mid_line) = if len - offset > TAIL_BYTES { (len - TAIL_BYTES, true) } else { (offset, false) };
    f.seek(SeekFrom::Start(start))?;
    let mut buf = Vec::with_capacity((len - start) as usize);
    f.take(len - start).read_to_end(&mut buf)?;
    let Some(last_nl) = buf.iter().rposition(|b| *b == b'\n') else { return Ok((String::new(), offset)) };
    let end = last_nl + 1;
    let from = if mid_line { buf.iter().position(|b| *b == b'\n').map_or(end, |i| i + 1) } else { 0 };
    let text = String::from_utf8_lossy(&buf[from.min(end)..end]).into_owned();
    Ok((text, start + end as u64))
}

/// 往前找的上限：一輪工具輸出再長也很少超過這麼多；只在還沒有任何讀數時讀一次。
pub const BACKWARD_BYTES: u64 = 32 * 1024 * 1024;

/// `path` 在 `end` 之前（往前最多 [`BACKWARD_BYTES`]）最後一筆 `token_count`。讀不到回 `None`。
pub fn last_token_count_with_total_before(path: &Path, end: u64) -> Option<(CodexUsage, Option<CodexTotalUsage>)> {
    let mut f = std::fs::File::open(path).ok()?;
    let start = end.saturating_sub(BACKWARD_BYTES);
    f.seek(SeekFrom::Start(start)).ok()?;
    let mut buf = Vec::with_capacity((end - start) as usize);
    f.take(end - start).read_to_end(&mut buf).ok()?;
    let from = if start > 0 { buf.iter().position(|b| *b == b'\n').map_or(buf.len(), |i| i + 1) } else { 0 };
    last_token_count_with_total(&String::from_utf8_lossy(&buf[from..]))
}

pub fn last_token_count_before(path: &Path, end: u64) -> Option<CodexUsage> {
    last_token_count_with_total_before(path, end).map(|(u, _)| u)
}

/// 讀取 rollout 檔尾最後一筆 `total_token_usage` 與 context tokens（`CodexUsage.input`）。
pub fn read_rollout_tokens(path: &Path) -> Option<(CodexTotalUsage, Option<i64>)> {
    let (text, new_offset) = read_new(path, 0).ok()?;
    let mut latest = last_token_count_with_total(&text);
    if latest.is_none() {
        latest = last_token_count_with_total_before(path, new_offset);
    }
    let (usage, total) = latest?;
    total.map(|t| (t, Some(usage.input)))
}

/// 更新記憶體中指定 session 的 total 讀數。
pub fn record_session_total(session_id: &str, total: CodexTotalUsage) {
    let mut s = store().lock().unwrap_or_else(|e| e.into_inner());
    for e in s.values_mut() {
        if e.session_id == session_id {
            e.total = Some(total);
        }
    }
}

async fn sync_lineage_tokens(
    pool: &SqlitePool,
    run: &db::Run,
    session_id: &str,
    total: CodexTotalUsage,
    context_tokens: Option<i64>,
) {
    let Ok(Some(bot)) = db::bot(pool, &run.bot_id).await else { return };
    let _ = db::lineage::record_rollout_tokens(pool, &bot.project_id, session_id, total.input, total.cached, total.output, context_tokens).await;
}

/// Run-scoped Codex cache observation. The App wrapper supplies only the database, local rollout
/// resolver, and bot-status event capability; parsing and incremental file reads stay here.
pub async fn refresh_codex_with_ports<R, E>(
    database: &DbContext<SqlitePool>,
    rollout: &R,
    events: &E,
    run: &db::Run,
) where
    R: CodexRolloutAccess,
    E: EventSink,
{
    let Some(session) = run.native_session_id.as_deref().map(str::trim).filter(|s| !s.is_empty()) else { return };
    let session_id = session.to_owned();
    match db::bot_host(database.pool(), &run.bot_id).await.as_deref() {
        Ok(host) if host == crate::config::LOCAL_HOST => {}
        Ok(_) => {
            let (changed, total_to_sync) = refresh_remote_inner(&run.id, &session_id, |offset, cap| rollout.remote_rollout_read(&run.id, &run.bot_id, &session_id, offset, cap)).await;
            if let Some((total, ctx)) = total_to_sync {
                sync_lineage_tokens(database.pool(), run, &session_id, total, ctx).await;
            }
            if changed {
                emit_bot_status(events, &run.bot_id).await;
            }
            return;
        }
        Err(_) => return,
    }
    let (known_path, offset) = {
        let mut s = store().lock().unwrap_or_else(|e| e.into_inner());
        let e = s.entry(run.id.clone()).or_default();
        if e.session_id != session_id {
            *e = Entry { session_id: session_id.clone(), ..Default::default() };
        }
        (e.path.clone(), e.offset)
    };
    let path = match known_path {
        Some(p) => p,
        None => {
            let Some(p) = rollout.local_rollout_path(&run.bot_id, &session_id).await else { return };
            p
        }
    };
    let p2 = path.clone();
    let known = store().lock().unwrap_or_else(|e| e.into_inner()).get(&run.id).is_some_and(|e| e.usage.is_some());
    let Ok(Ok((text, new_offset, latest_pair))) = tokio::task::spawn_blocking(move || {
        let (text, new_offset) = read_new(&p2, offset)?;
        let mut latest = last_token_count_with_total(&text);
        if latest.is_none() && !known {
            latest = last_token_count_with_total_before(&p2, new_offset);
        }
        Ok::<_, std::io::Error>((text, new_offset, latest))
    })
    .await
    else {
        return;
    };
    let _ = text;
    let latest = latest_pair.map(|(u, _)| u);
    let latest_total = latest_pair.and_then(|(_, t)| t);
    let (changed, total_to_sync) = {
        let mut s = store().lock().unwrap_or_else(|e| e.into_inner());
        let Some(e) = s.get_mut(&run.id).filter(|e| e.session_id == session_id) else { return };
        e.path = Some(path);
        e.offset = new_offset;
        let changed = latest.is_some() && latest != e.usage;
        if latest.is_some() {
            e.usage = latest;
        }
        let total_to_sync = match latest_total {
            Some(t) if e.total != Some(t) => {
                e.total = Some(t);
                Some((t, latest.map(|u| u.input)))
            }
            _ => None,
        };
        (changed, total_to_sync)
    };
    if let Some((total, ctx)) = total_to_sync {
        sync_lineage_tokens(database.pool(), run, &session_id, total, ctx).await;
    }
    if changed {
        emit_bot_status(events, &run.bot_id).await;
    }
}

/// 遠端 codex 的一輪：距上次打 host 不到 [`REMOTE_EVERY`] 就不讀。位移與本機一樣只在記憶體（`Entry::offset`）。
/// 第一次（位移為 0）傳 `None` 讓實作讀檔尾（最多 [`TAIL_BYTES`]）；檔尾找不到 `token_count`、又還沒有任何讀數，
/// 往前補一次到 [`REMOTE_BACKWARD_BYTES`]（每個 session 只試一次）。讀失敗保留上一次讀數、不前進位移，仍記下這次時間（退避到下一個間隔）。
/// 回傳讀數是否變動（呼叫端據此投影）。呼叫端應以 [`spawn_remote_once`] 另外跑，巡邏不等它。
pub async fn refresh_remote<F, Fut>(run_id: &str, session: &str, read: F) -> bool
where
    F: Fn(Option<u64>, u64) -> Fut,
    Fut: Future<Output = Option<RemoteRollout>>,
{
    refresh_remote_inner(run_id, session, read).await.0
}

async fn refresh_remote_inner<F, Fut>(run_id: &str, session: &str, read: F) -> (bool, Option<(CodexTotalUsage, Option<i64>)>)
where
    F: Fn(Option<u64>, u64) -> Fut,
    Fut: Future<Output = Option<RemoteRollout>>,
{
    let (offset, known) = {
        let mut s = store().lock().unwrap_or_else(|e| e.into_inner());
        let e = s.entry(run_id.to_owned()).or_default();
        if e.session_id != session {
            *e = Entry { session_id: session.to_owned(), ..Default::default() };
        }
        if e.remote_at.is_some_and(|at| at.elapsed() < REMOTE_EVERY) {
            return (false, None);
        }
        e.remote_at = Some(Instant::now());
        ((e.offset > 0).then_some(e.offset), e.usage.is_some())
    };
    let Some(mut now) = read(offset, TAIL_BYTES).await else { return (false, None) };
    let mut latest_pair = last_token_count_with_total(&now.text);
    if latest_pair.is_none() && !known && claim_wide(run_id, session) {
        if let Some(wide) = read(None, REMOTE_BACKWARD_BYTES).await {
            latest_pair = last_token_count_with_total(&wide.text);
            now = wide;
        }
    }
    let latest = latest_pair.map(|(u, _)| u);
    let latest_total = latest_pair.and_then(|(_, t)| t);
    let mut s = store().lock().unwrap_or_else(|e| e.into_inner());
    let Some(e) = s.get_mut(run_id).filter(|e| e.session_id == session) else { return (false, None) };
    e.offset = now.next;
    let changed = latest.is_some() && latest != e.usage;
    if latest.is_some() {
        e.usage = latest;
    }
    let total_to_sync = match latest_total {
        Some(t) if e.total != Some(t) => {
            e.total = Some(t);
            Some((t, latest.map(|u| u.input)))
        }
        _ => None,
    };
    (changed, total_to_sync)
}

/// 這個 session 的往前補還沒試過：是就標成試過並回 `true`。
fn claim_wide(run_id: &str, session: &str) -> bool {
    let mut s = store().lock().unwrap_or_else(|e| e.into_inner());
    match s.get_mut(run_id).filter(|e| e.session_id == session) {
        Some(e) if !e.remote_wide_tried => {
            e.remote_wide_tried = true;
            true
        }
        _ => false,
    }
}

fn inflight() -> &'static Mutex<HashSet<String>> {
    static S: OnceLock<Mutex<HashSet<String>>> = OnceLock::new();
    S.get_or_init(Default::default)
}

/// 在飛的 run 離開時清掉（含 future 被取消）。
struct Inflight(String);

impl Drop for Inflight {
    fn drop(&mut self) {
        inflight().lock().unwrap_or_else(|e| e.into_inner()).remove(&self.0);
    }
}

/// 遠端讀取不能拖住巡邏（SSH 慢或卡住都只影響這一顆）：另外 spawn，同一 run 同時最多一個在飛，在飛就不另起。
/// 回傳是否真的起了一個。
pub fn spawn_remote_once<Fut>(run_id: &str, work: Fut) -> bool
where
    Fut: Future<Output = ()> + Send + 'static,
{
    if !inflight().lock().unwrap_or_else(|e| e.into_inner()).insert(run_id.to_owned()) {
        return false;
    }
    let guard = Inflight(run_id.to_owned());
    tokio::spawn(Box::pin(async move {
        let _guard = guard;
        work.await
    }));
    true
}

async fn emit_bot_status<E: EventSink>(events: &E, bot_id: &str) {
    if let Err(error) = events.bot_status_changed(bot_id).await {
        tracing::warn!(bot = %bot_id, error = ?error, "prompt cache bot-status projection failed");
    }
}

fn pct1(n: f64) -> f64 {
    (n * 10.0).round() / 10.0
}

/// `"1h"`／`"5m"`／`"300s"`（或數字秒）→ 秒。
fn ttl_secs_of(v: Option<&Value>) -> Option<i64> {
    match v? {
        Value::Number(n) => n.as_i64().filter(|n| *n > 0),
        Value::String(s) => {
            let s = s.trim();
            let unit = s.chars().last()?;
            let n: i64 = s[..s.len() - unit.len_utf8()].trim().parse().ok()?;
            let mul = match unit {
                's' => 1,
                'm' => 60,
                'h' => 3600,
                _ => return None,
            };
            (n > 0).then(|| n.checked_mul(mul)).flatten()
        }
        _ => None,
    }
}

/// claude 2.1.336 起 statusLine 的 `used_percentage` 以自動壓縮視窗為分母，之前才是 `context_window_size`。
/// 版本明確是 2.1.336 以後才回 `false`；版本缺或解不開一律當舊版（沿用舊的反推，不改既有讀數）。
pub fn claude_pct_is_legacy(status: &Value) -> bool {
    status.get("version").and_then(Value::as_str).and_then(crate::changelog::parse_version).is_none_or(|v| v < vec![2, 1, 336])
}

/// claude：從 statusLine 原 JSON 挑精簡欄位。沒有 `prompt_cache` 這塊（舊版 claude）回 `Null`。
/// token 數：`current_usage` 加總，其次 `total_input_tokens`（>0），都沒有且是舊版才由 `used_percentage × size` 反推。
/// 百分比＝token÷視窗（與明細同分母）；沒有 token 時只有舊版才退回 `used_percentage`。
pub fn from_statusline(status_json: &str) -> Value {
    let Ok(v) = serde_json::from_str::<Value>(status_json) else { return Value::Null };
    let Some(pc) = v.get("prompt_cache").filter(|p| p.is_object()) else { return Value::Null };
    let legacy = claude_pct_is_legacy(&v);
    let ctx = v.get("context_window");
    let pct = ctx.and_then(|c| c.get("used_percentage")).and_then(Value::as_f64);
    let size = ctx.and_then(|c| c.get("context_window_size")).and_then(Value::as_i64).filter(|s| *s > 0);
    let usage_sum = ctx.and_then(|c| c.get("current_usage")).filter(|u| u.is_object()).map(|u| {
        ["input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"]
            .iter()
            .filter_map(|k| u.get(*k).and_then(Value::as_i64))
            .sum::<i64>()
    });
    let total = ctx.and_then(|c| c.get("total_input_tokens")).and_then(Value::as_i64).filter(|n| *n > 0);
    let reversed = legacy.then(|| pct.zip(size).map(|(p, s)| (p / 100.0 * s as f64).round() as i64)).flatten();
    let tokens = usage_sum.filter(|n| *n > 0).or(total).or(reversed);
    let by_window = tokens.zip(size).map(|(t, s)| pct1(t as f64 / s as f64 * 100.0)).filter(|p| (0.0..=100.0).contains(p));
    let context_pct = by_window.or_else(|| legacy.then_some(pct).flatten().map(pct1));
    json!({
        "source": "statusline",
        "warm": pc.get("warm").and_then(Value::as_bool),
        "expires_at": pc.get("expires_at").and_then(Value::as_i64),
        "ttl_secs": ttl_secs_of(pc.get("ttl")),
        "recache_tokens_if_cold": pc.get("recache_tokens_if_cold").and_then(Value::as_i64),
        "hit_ratio": pc.get("hit_ratio").and_then(Value::as_f64),
        "last_miss_cause": pc.get("last_miss_cause").filter(|c| c.is_string()),
        "caching_observed": pc.get("caching_observed").and_then(Value::as_bool),
        "context_used_pct": context_pct,
        "context_used_tokens": tokens,
        "context_size": size,
    })
}

/// codex：由 rollout 最後一筆 `token_count` 推算。有 TTL 時到期＝事件時間＋TTL、`warm` 以 `now_ms` 為準；
/// 沒有 TTL（[`crate::cache_clock::ttl_secs`]，codex 不因閒置冷掉）＝一直熱、`expires_at`／`ttl_secs` 為 `null`。
pub fn from_codex_usage(u: &CodexUsage, ttl_secs: Option<i64>, now_ms: i64) -> Value {
    let expires_ms = ttl_secs.map(|ttl| u.at_ms + ttl * 1000);
    json!({
        "source": "rollout_estimate",
        "warm": expires_ms.is_none_or(|exp| now_ms < exp),
        "expires_at": expires_ms.map(|exp| exp / 1000),
        "ttl_secs": ttl_secs,
        "recache_tokens_if_cold": u.input,
        "hit_ratio": (u.input > 0).then(|| (u.cached as f64 / u.input as f64 * 1000.0).round() / 1000.0),
        "last_miss_cause": Value::Null,
        "caching_observed": u.cached > 0,
        "context_used_pct": (u.window > 0).then(|| pct1(u.input as f64 / u.window as f64 * 100.0)),
        "context_used_tokens": u.input,
        "context_size": (u.window > 0).then_some(u.window),
    })
}

/// codex run 目前的 context 用量百分比（rollout 最近一筆 `token_count`：這次請求讀進去的 context ÷ 視窗）；還沒讀到／視窗不明回 `None`。
/// 保溫的熱壓門檻用（`primary_keep_warm::context_used_pct`）。
pub fn codex_context_pct(run_id: &str) -> Option<f64> {
    let u = store().lock().unwrap_or_else(|e| e.into_inner()).get(run_id).and_then(|e| e.usage)?;
    (u.window > 0).then(|| u.input as f64 / u.window as f64 * 100.0)
}

/// 網頁看見的「讀數失效」旗標（`runs.status_json` 的 `_agm_context_unknown`，值為 `true`）：剛 resume／壓縮，
/// 還沒有真的用量讀數，context 不是 0% 而是未知（[`mask_invalidated_context`]）。
pub const CONTEXT_UNKNOWN_KEY: &str = "_agm_context_unknown";

/// 有 `_agm_context_invalidated`（resume 或壓縮之後的界線）、而且 context 裡沒有任何實際用量（空重繪的 0／null）＝讀數失效。
/// 這時 `used_percentage`、`total_input_tokens` 變成 `null`，並標 [`CONTEXT_UNKNOWN_KEY`]；網頁照 `null` 顯示「context —」，
/// 不把 0 當成真的 0%。有真讀數（任一欄位大於 0）就不動，下一回合的 statusLine 會自然取代界線。
/// 只給網頁看的副本，DB 裡的原文不改（`primary_keep_warm` 等保守判斷仍讀原文）。沒有影響＝`None`。
pub fn mask_invalidated_context(raw: &str) -> Option<String> {
    let mut v: Value = serde_json::from_str(raw).ok()?;
    v.get("_agm_context_invalidated")?;
    let ctx = v.get("context_window").filter(|c| c.is_object())?;
    let positive = |key: &str| ctx.get(key).and_then(Value::as_f64).is_some_and(|n| n > 0.0);
    let usage_sum = ctx.get("current_usage").and_then(Value::as_object).map(|u| {
        ["input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"]
            .iter()
            .filter_map(|k| u.get(*k).and_then(Value::as_f64))
            .sum::<f64>()
    });
    if positive("used_percentage") || positive("total_input_tokens") || usage_sum.is_some_and(|n| n > 0.0) {
        return None;
    }
    let ctx = v.get_mut("context_window")?.as_object_mut()?;
    ctx.insert("used_percentage".into(), Value::Null);
    ctx.insert("total_input_tokens".into(), Value::Null);
    ctx.remove("current_usage");
    v[CONTEXT_UNKNOWN_KEY] = json!(true);
    Some(v.to_string())
}

/// 在 run JSON 上補 `prompt_cache`（claude／codex；grok、沒有資料＝`null`）；沒有 run（`null`）不動。
/// claude 的 `status_json` 若是讀數失效（[`mask_invalidated_context`]），會換成遮罩後的副本再挑欄位。
pub fn annotate(run_json: &mut Value, kind: &str, now_ms: i64) {
    let Some(o) = run_json.as_object_mut() else { return };
    if kind == "claude" {
        if let Some(masked) = o.get("status_json").and_then(Value::as_str).and_then(mask_invalidated_context) {
            o.insert("status_json".into(), Value::String(masked));
        }
    }
    let pc = match kind {
        "claude" => o.get("status_json").and_then(Value::as_str).map_or(Value::Null, from_statusline),
        "codex" => {
            let usage = o.get("id").and_then(Value::as_str).and_then(|id| store().lock().unwrap_or_else(|e| e.into_inner()).get(id).and_then(|e| e.usage));
            usage.map_or(Value::Null, |u| from_codex_usage(&u, crate::cache_clock::ttl_secs("codex"), now_ms))
        }
        _ => Value::Null,
    };
    o.insert("prompt_cache".into(), pc);
}

#[cfg(test)]
mod lineage_sync_tests {
    use super::*;

    struct FakeRollout {
        path: Option<PathBuf>,
    }

    impl CodexRolloutAccess for FakeRollout {
        async fn local_rollout_path<'a>(&'a self, _bot: &'a String, _session: &'a String) -> Option<PathBuf> {
            self.path.clone()
        }
        async fn remote_rollout_read<'a>(&'a self, _run: &'a String, _bot: &'a String, _session: &'a String, _offset: Option<u64>, _cap: u64) -> Option<RemoteRollout> {
            None
        }
    }

    struct NullEvents;
    impl EventSink for NullEvents {
        async fn emit<'a>(&'a self, _event: am_ports::EventEnvelope) -> Result<am_ports::EventSeq, am_ports::PortError> {
            Ok(0)
        }
        async fn bot_status_changed<'a>(&'a self, _bot: &'a str) -> Result<(), am_ports::PortError> {
            Ok(())
        }
    }

    struct TempFile(PathBuf);
    impl Drop for TempFile {
        fn drop(&mut self) {
            let _ = std::fs::remove_file(&self.0);
        }
    }

    #[tokio::test]
    async fn refresh_codex_writes_rollout_total_to_lineage_sessions_and_skips_when_missing() {
        let db_path = std::env::temp_dir().join(format!("am-lineage-db-{}.sqlite3", db::ulid())); // scratch-guard: allow TempFile Drop removes the temp DB file
        let _db_guard = TempFile(db_path.clone());
        let pool = db::open_with(&db_path, &[]).await.unwrap();
        sqlx::query("INSERT INTO projects(id,path,label,created_at)VALUES('p1','/tmp/p1','p1','t')").execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at)VALUES('b1','p1','worker','codex','tok','t')").execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO runs(id,bot_id,state,agent_status,workspace_id,pane_id,native_session_id,started_at)VALUES('run-sync-1','b1','running','idle','ws','pane','sess-child','t')")
            .execute(&pool)
            .await
            .unwrap();
        let run: db::Run = sqlx::query_as("SELECT * FROM runs WHERE id = 'run-sync-1'").fetch_one(&pool).await.unwrap();

        db::lineage::advance(&pool, "p1", "web", "sess-parent", db::lineage::Fields::default()).await.unwrap();
        db::lineage::record_rollout_tokens(&pool, "p1", "sess-parent", 100_000, 80_000, 2_000, None).await.unwrap();
        db::lineage::create(&pool, "p1", "web", "sess-child", db::lineage::Fields { parent_session_id: Some("sess-parent".into()), ..Default::default() }).await.unwrap();

        let rollout_path = std::env::temp_dir().join(format!("am-lineage-sync-{}.jsonl", db::ulid())); // scratch-guard: allow TempFile Drop removes the temp rollout file
        let _guard = TempFile(rollout_path.clone());
        std::fs::write(
            &rollout_path,
            concat!(
                r#"{"timestamp":"2026-11-21T10:00:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":130000,"cached_input_tokens":105000,"output_tokens":2400},"last_token_usage":{"input_tokens":30000,"cached_input_tokens":25000,"output_tokens":400},"model_context_window":258400}}}"#,
                "\n"
            ),
        )
        .unwrap();

        let db_ctx = DbContext::new(pool.clone());

        refresh_codex_with_ports(&db_ctx, &FakeRollout { path: None }, &NullEvents, &run).await;
        let before = db::lineage::list(&pool, "p1", Some("web"), Some("active")).await.unwrap();
        assert_eq!((before[0].input_tokens, before[0].cached_input_tokens, before[0].output_tokens), (0, 0, 0));

        refresh_codex_with_ports(&db_ctx, &FakeRollout { path: Some(rollout_path) }, &NullEvents, &run).await;
        let after = db::lineage::list(&pool, "p1", Some("web"), Some("active")).await.unwrap();
        assert_eq!((after[0].input_tokens, after[0].cached_input_tokens, after[0].output_tokens), (30_000, 25_000, 400));
        assert_eq!(after[0].context_tokens, Some(30_000));

        refresh_codex_with_ports(&db_ctx, &FakeRollout { path: None }, &NullEvents, &run).await;
        let again = db::lineage::list(&pool, "p1", Some("web"), Some("active")).await.unwrap();
        assert_eq!((again[0].input_tokens, again[0].cached_input_tokens, again[0].output_tokens), (30_000, 25_000, 400));
    }

    #[test]
    fn read_rollout_tokens_reads_latest_total_and_context_tokens() {
        let rollout_path = std::env::temp_dir().join(format!("am-rollout-read-{}.jsonl", db::ulid())); // scratch-guard: allow TempFile Drop removes the temp rollout file
        let _guard = TempFile(rollout_path.clone());
        std::fs::write(
            &rollout_path,
            concat!(
                r#"{"timestamp":"2026-11-21T10:00:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":50000,"cached_input_tokens":40000,"output_tokens":1500},"last_token_usage":{"input_tokens":12000,"cached_input_tokens":10000,"output_tokens":300},"model_context_window":258400}}}"#,
                "\n"
            ),
        )
        .unwrap();

        let (total, ctx) = read_rollout_tokens(&rollout_path).unwrap();
        assert_eq!(total, CodexTotalUsage { input: 50_000, cached: 40_000, output: 1_500 });
        assert_eq!(ctx, Some(12_000));
    }
}
