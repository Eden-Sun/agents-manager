//! 每顆 bot「最後一次 API 活動」的時間，給網頁在主力晶片底色畫 prompt cache 倒數（SPEC §6.5j）。
//!
//! 不存新欄位：用現有資料推算、取最晚的那個——
//! * 最近一筆非 queued 回合的 `completed_at`（`turns`，持久）；
//! * claude statusLine 的「API 指紋」變了的那一刻（記憶體帳，run id → 時間）：statusLine 每則 assistant 訊息後
//!   都會重送，但閒置時的重繪也會送；只有 `cost.total_api_duration_ms`／`context_window` 用量變了才算真的打過 API；
//! * `blocked` 的 `agent_status_since`：停在提示上那一刻正是模型剛回完。
//!
//! 回合進行中（`agent_status == "working"` 或有 in-flight 回合）＝熱，`last_api_at` 給現在。
//! 主力的保溫回合（[`crate::primary_keep_warm`]，`client_request_id` 以 `keep-warm:` 開頭，舊資料是 `keepalive:`）**不算活動**：回合時間、statusLine 指紋、
//! 「進行中＝現在」都排除，`last_api_at` 照真實年齡往上數；保溫讓 cache 實際變熱的時間另放 `cache_kept_warm_at`，網頁用它算顏色；熱壓之後視為涼掉，`cache_kept_warm_at` 不含熱壓、也不含熱壓之前的保溫。
//! TTL 依 kind：claude 與 agy 為 3600 秒（1 小時，與 claude 相同）；
//! agy 的「最後活動」來自 transcript 最後一筆 assistant 的 `created_at`（[`on_agy_transcript`]）；落在保溫回合時間窗裡的回覆是保溫自己的，不記（[`record_agy_transcript`]，#2326）。
//! codex 的 cache 不會因閒置冷掉（使用者 2026-10-24），不帶 TTL（`last_api_at` 照帶、不畫倒數、不保溫）；grok 未知不帶。
//! agy 與 claude 一樣保溫、熱壓（#2326）：主力 agy 的保溫回合同樣不算活動，熱壓時點是保溫後 58 分。
//! 兩個欄位都掛在 run JSON（`/api/state` 的 `bot.run` 與 `bot_status` 事件的 `run`）；daemon 重啟後記憶體帳歸零，
//! 退回回合時間。

use crate::db;
use serde_json::Value;
use sqlx::SqlitePool;
use std::collections::HashMap;
use std::sync::{LazyLock, Mutex, OnceLock};

/// 這種 kind 的 prompt cache 存活秒數；`None`＝沒有閒置到期（codex）或不知道，網頁不畫倒數、也不保溫。
pub fn ttl_secs(kind: &str) -> Option<i64> {
    match kind {
        "claude" | "agy" => Some(3600),
        _ => None,
    }
}

/// claude-api 的 prompt cache 存活秒數：每個回合送出時可選 300（預設，5 分鐘）或 3600（1 小時，`cache_control.ttl="1h"`）。
pub const API_TTL_DEFAULT_SECS: i64 = 300;
pub const API_TTL_LONG_SECS: i64 = 3600;

/// 帶上最後一回合的 TTL：claude-api 用它（不是 3600 就當預設 300），其他 kind 同 [`ttl_secs`]。
pub fn ttl_secs_for(kind: &str, api_ttl: Option<i64>) -> Option<i64> {
    if kind == crate::config::CLAUDE_API_KIND {
        return Some(if api_ttl == Some(API_TTL_LONG_SECS) { API_TTL_LONG_SECS } else { API_TTL_DEFAULT_SECS });
    }
    ttl_secs(kind)
}

/// codex 的 prompt cache 不會因閒置冷掉（使用者 2026-10-24）：派工挑 child 時視同一直是熱的。
pub fn never_cools(kind: &str) -> bool {
    kind == "codex"
}

/// 有「最後一次 API 活動」可推的 kind（`last_api_at`）。
fn tracks_activity(kind: &str) -> bool {
    ttl_secs(kind).is_some() || never_cools(kind) || kind == crate::config::CLAUDE_API_KIND
}

/// 最近一筆真的送出去的回合（不含 queued）。
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct LastTurn {
    pub status: String,
    pub completed_at: Option<String>,
    /// 最近一次成功的保溫回合讓 cache 變熱的時間；沒做過、或之後熱壓過（視為涼掉）是 `None`。
    pub kept_warm_at: Option<String>,
    /// 使用者按了「不用保溫」：這顆主力這一輪閒置跳過保溫與熱壓（`keep_warm_skip` 表有它的列）。
    pub keep_warm_skip: bool,
    /// 最近一次保溫回覆完成的時間；比它晚的非保溫回合（使用者送了新 prompt）一出現就是 `None`。
    pub keep_warm_replied_at: Option<String>,
    /// 最近一次手動 `/compact` 或熱壓的說明時間，而且之後沒有新的非保溫回合；沒壓過、或壓縮後使用者又送了 prompt 是 `None`。
    /// 這兩種會讓快取作廢、停掉倒數；系統自己的壓縮看 [`LastTurn::system_compacted_at`]。
    pub compacted_at: Option<String>,
    /// 最近一次系統壓縮（閒置、自動、不明）的說明時間，且晚於最近一筆回合的建立時間。它把快取的計時起點移到壓縮完成，不停倒數。
    pub system_compacted_at: Option<String>,
    /// 這一回合送出時選的快取保留秒數（`turns.cache_ttl_secs`，300／3600）；只有 claude-api 用，其他 kind 忽略。
    pub cache_ttl_secs: Option<i64>,
}

/// 壓縮收尾回合與 statusLine 重送離壓縮說明有幾秒的誤差：活動不比壓縮早超過這麼久才算「壓縮之後」。
const COMPACT_SKEW_SECS: i64 = 30;

/// 壓縮過後 prompt cache 已作廢（context 也變小）：最後一次壓縮不早於最後一次真的活動（容許 [`COMPACT_SKEW_SECS`] 誤差）
/// ＝倒數停掉、也不保溫；之後有新回合 `compacted_at` 變 `None`（或活動晚於壓縮）就照常。`last_api_at` 是回合進行中的「現在」時不會成立。
pub fn compacted_since(last_api_at: Option<&str>, last_turn: Option<&LastTurn>) -> bool {
    let (Some(at), Some(c)) = (last_api_at.and_then(db::parse_ts), last_turn.and_then(|t| t.compacted_at.as_deref()).and_then(db::parse_ts)) else {
        return false;
    };
    c + chrono::Duration::seconds(COMPACT_SKEW_SECS) >= at
}
fn store() -> &'static Mutex<HashMap<String, String>> {
    static S: OnceLock<Mutex<HashMap<String, String>>> = OnceLock::new();
    S.get_or_init(Default::default)
}

/// statusLine 裡「打過 API 才會變」的那幾個值；一個都沒有回 `None`。
fn api_fingerprint(status_json: &str) -> Option<String> {
    let v: Value = serde_json::from_str(status_json).ok()?;
    let parts = [
        v.pointer("/cost/total_api_duration_ms"),
        v.pointer("/context_window/total_input_tokens"),
        v.pointer("/context_window/total_output_tokens"),
        v.pointer("/context_window/current_usage"),
    ];
    if parts.iter().all(|p| p.is_none_or(Value::is_null)) {
        return None;
    }
    serde_json::to_string(&parts).ok()
}

/// statusLine 換了內容：API 指紋前後都讀得到而且不同，才記下 `at`（閒置重繪、剛起來的第一份都不算）。
pub fn on_statusline(run_id: &str, old: Option<&str>, new: Option<&str>, at: &str) -> bool {
    if crate::primary_keep_warm::window_open(run_id) || crate::primary_keep_warm::echo_open(run_id) {
        return false;
    }
    let (Some(old), Some(new)) = (old.and_then(api_fingerprint), new.and_then(api_fingerprint)) else {
        return false;
    };
    if old == new {
        return false;
    }
    store().lock().unwrap_or_else(|e| e.into_inner()).insert(run_id.to_string(), at.to_string());
    true
}

/// 這個 run 最後一次從 statusLine 看到 API 活動的時間（記憶體帳）。
pub fn statusline_at(run_id: &str) -> Option<String> {
    store().lock().unwrap_or_else(|e| e.into_inner()).get(run_id).cloned()
}

fn received() -> &'static Mutex<HashMap<String, String>> {
    static R: OnceLock<Mutex<HashMap<String, String>>> = OnceLock::new();
    R.get_or_init(Default::default)
}

/// statusLine 最後一次送進 daemon 的時間（不論指紋有沒有變）。statusLine 的 `prompt_cache` 只在它不比最近一次真的活動舊時才採信。
pub fn on_statusline_received(run_id: &str, at: &str) {
    received().lock().unwrap_or_else(|e| e.into_inner()).insert(run_id.to_string(), at.to_string());
}

/// [`on_statusline_received`] 記下的時間；daemon 重啟後歸零（退回推算）。
pub fn statusline_received_at(run_id: &str) -> Option<String> {
    received().lock().unwrap_or_else(|e| e.into_inner()).get(run_id).cloned()
}

/// 不在 `active` 裡的 run（結束了）不留記錄。帳是全域的，測試版的巡邏不呼叫（同 `prompt_suggestion::retain_runs`）。
#[cfg_attr(test, allow(dead_code))]
pub fn retain_runs(active: &[String]) {
    store().lock().unwrap_or_else(|e| e.into_inner()).retain(|id, _| active.contains(id));
    received().lock().unwrap_or_else(|e| e.into_inner()).retain(|id, _| active.contains(id));
    crate::primary_keep_warm::retain_runs(active);
}

/// 推算 `last_api_at`（純函式）：TTL 不明回 `None`；進行中回 `now`；否則各來源取最晚，一個都沒有回 `None`。
pub fn derive(
    kind: &str,
    agent_status: Option<&str>,
    status_since: Option<&str>,
    last_turn: Option<&LastTurn>,
    statusline: Option<&str>,
    now: &str,
) -> Option<String> {
    if !tracks_activity(kind) {
        return None;
    }
    if agent_status == Some("working") || last_turn.is_some_and(|t| t.status == "in_flight") {
        return Some(now.to_string());
    }
    let blocked_since = status_since.filter(|_| agent_status == Some("blocked"));
    [last_turn.and_then(|t| t.completed_at.as_deref()), last_turn.and_then(|t| t.system_compacted_at.as_deref()), statusline, blocked_since]
        .into_iter()
        .flatten()
        .filter_map(db::parse_ts)
        .max()
        .map(db::iso_at)
}

/// agy 的保溫回合在 transcript 留下的回覆不是活動：`bot_id` 的保溫回合（`keep-warm:` 開頭）時間窗內（送出前 [`COMPACT_SKEW_SECS`] 起，
/// 完成後 [`COMPACT_SKEW_SECS`] 內；還沒完成的最多 15 分鐘）的 assistant 回覆，回 `true`。
pub async fn is_keep_warm_reply(pool: &SqlitePool, bot_id: &str, at: &str) -> anyhow::Result<bool> {
    let Some(at) = db::parse_ts(at) else { return Ok(false) };
    let skew = chrono::Duration::seconds(COMPACT_SKEW_SECS);
    let spans: Vec<(String, Option<String>)> = sqlx::query_as(&format!(
        "SELECT t.created_at, t.completed_at FROM turns t JOIN conversations c ON c.id = t.conversation_id
          WHERE c.bot_id = ? AND {}",
        keep_warm_crid_sql("t.client_request_id")
    ))
    .bind(bot_id)
    .fetch_all(pool)
    .await?;
    Ok(spans.iter().any(|(created, completed)| {
        let Some(created) = db::parse_ts(created) else { return false };
        if at < created - skew {
            return false;
        }
        match completed.as_deref().and_then(db::parse_ts) {
            Some(done) => at <= done + skew,
            None => at <= created + chrono::Duration::minutes(15),
        }
    }))
}

/// agy 讀到 transcript 的最後一筆 assistant：保溫自己的回覆不記（不前移 `last_api_at`，保溫後的熱壓時點不變），其餘照 [`on_agy_transcript`]。
pub async fn record_agy_transcript(pool: &SqlitePool, bot_id: &str, run_id: &str, at: &str) -> anyhow::Result<()> {
    if is_keep_warm_reply(pool, bot_id, at).await? {
        return Ok(());
    }
    on_agy_transcript(run_id, at);
    Ok(())
}

/// agy 讀到 transcript 時記下最後一筆 assistant 回覆的時間（`created_at`，UTC ISO）。同一個記憶體帳（[`statusline_at`]）：
/// 只往後推，不倒退（讀到舊的紀錄檔不會把年齡拉回去）。daemon 重啟後歸零，退回回合時間，跟 claude 的 statusLine 一樣。
pub fn on_agy_transcript(run_id: &str, at: &str) {
    let Some(new) = db::parse_ts(at) else { return };
    let mut m = store().lock().unwrap_or_else(|e| e.into_inner());
    let newer = m.get(run_id).and_then(|old| db::parse_ts(old)).is_none_or(|old| new > old);
    if newer {
        m.insert(run_id.to_string(), db::iso_at(new));
    }
}

/// 在 run JSON（`background_jobs::run_json` 的結果）上補 `last_api_at` 與 `cache_ttl_secs`；沒有 run（`null`）不動。
/// claude-api 沒有 statusLine／pane：最後活動只看回合時間與「進行中＝現在」；TTL 用**最後一回合送出時選的**（`turns.cache_ttl_secs`）。
pub fn annotate(run_json: &mut Value, kind: &str, last_turn: Option<&LastTurn>) {
    let api_ttl = last_turn.and_then(|t| t.cache_ttl_secs);
    let Some(o) = run_json.as_object_mut() else { return };
    let mut status = o.get("agent_status").and_then(Value::as_str).map(str::to_owned);
    let run_id = o.get("id").and_then(Value::as_str).map(str::to_owned);
    if status.as_deref() == Some("working")
        && last_turn.is_none_or(|t| t.status != "in_flight")
        && run_id.as_deref().is_some_and(crate::primary_keep_warm::window_open)
    {
        status = Some("idle".into());
    }
    let since = o.get("agent_status_since").and_then(Value::as_str).map(str::to_owned);
    let line = o.get("id").and_then(Value::as_str).and_then(statusline_at);
    let at = derive(kind, status.as_deref(), since.as_deref(), last_turn, line.as_deref(), &db::now());
    o.insert("last_api_at".into(), at.clone().into());
    let ttl = ttl_secs_for(kind, api_ttl);
    o.insert("cache_ttl_secs".into(), ttl.into());
    let compacted = ttl.is_some() && status.as_deref() != Some("working") && compacted_since(at.as_deref(), last_turn);
    o.insert("cache_compacted".into(), compacted.into());
    o.insert("cache_kept_warm_at".into(), last_turn.and_then(|t| t.kept_warm_at.clone()).into());
    o.insert("keep_warm_skip".into(), last_turn.is_some_and(|t| t.keep_warm_skip).into());
    o.insert("keep_warm_replied_at".into(), last_turn.and_then(|t| t.keep_warm_replied_at.clone()).into());
    crate::prompt_cache::annotate(run_json, kind, chrono::Utc::now().timestamp_millis());
}

#[allow(unused_imports)]
pub use crate::db::predicates::{
    any_compact_note_sql, is_keep_warm_crid, manual_or_warm_compact_note_sql, system_compact_note_sql, COMPACT_NOTE_PREFIXES, keep_warm_crid_sql, warm_compact_note_sql,
    KEEP_WARM_CRID_PREFIX, LEGACY_KEEP_WARM_CRID_PREFIX, LEGACY_WARM_COMPACT_NOTE_PREFIX, WARM_COMPACT_NOTE_PREFIX,
};

/// 最近一筆**不是保溫**的回合，加上最近一次讓 cache 變熱的保溫（成功的保溫回合，完成時間，在飛中用建立時間）、
/// 「不用保溫」旗標，以及最近一次保溫回覆（完成的保溫回合，且之後沒有非保溫回合）。
/// **熱壓不算讓 cache 變熱**（使用者 2026-10-05）：熱壓之後視為涼掉，所以比最近一次熱壓訊息早的保溫不再算——
/// 晶片從熱壓那刻起顯示涼，直到真的活動重新計時（新的保溫時間自然比熱壓晚）。
/// 兩個保溫欄位各自只算一次最大值再比較（「比門檻大的最大值」＝「最大值比門檻大時的最大值」；「之後沒有非保溫回合」＝「最新的保溫回合比最新的非保溫回合晚」），
/// 配 `turns_keep_warm`／`messages_system_conv` partial index：以前子查詢逐列重算，長對話一段就幾十 ms。
static LAST_TURN_SQL: LazyLock<String> = LazyLock::new(|| {
    let kw_k = keep_warm_crid_sql("k.client_request_id");
    let kw_u = keep_warm_crid_sql("u.client_request_id");
    let kw_t = keep_warm_crid_sql("client_request_id");
    let note = warm_compact_note_sql("m.content");
    let manual_note = manual_or_warm_compact_note_sql("m.content");
    let system_note = system_compact_note_sql("m.content");
    format!(
        "SELECT c.bot_id, t.status, t.completed_at,
       NULLIF((SELECT CASE WHEN mk > COALESCE(w, '') THEN mk END FROM (
                 SELECT (SELECT MAX(COALESCE(k.completed_at, k.created_at)) FROM turns k
                          WHERE k.conversation_id = c.id AND {kw_k}
                            AND k.status IN ('in_flight','completed','completed_fallback')) AS mk,
                        (SELECT MAX(m.created_at) FROM messages m
                          WHERE m.conversation_id = c.id AND m.role = 'system' AND {note}) AS w)), '') AS kept_warm_at,
       COALESCE((SELECT NULLIF(MAX(m.created_at), '') FROM messages m WHERE m.conversation_id = c.id AND m.role = 'system' AND {manual_note}
          AND m.created_at > t.created_at),
         CASE WHEN t.status IN ('completed','completed_fallback') AND EXISTS(SELECT 1 FROM messages u WHERE u.turn_id = t.id AND u.role = 'user'
           AND (trim(u.content) = '/compact' OR trim(u.content) LIKE '/compact %')) THEN t.completed_at END) AS compacted_at,
       (SELECT NULLIF(MAX(m.created_at), '') FROM messages m WHERE m.conversation_id = c.id AND m.role = 'system' AND {system_note}
          AND m.created_at > t.created_at) AS system_compacted_at,
       t.cache_ttl_secs AS cache_ttl_secs,
       EXISTS(SELECT 1 FROM keep_warm_skip s WHERE s.bot_id = c.bot_id) AS keep_warm_skip,
       (SELECT CASE WHEN kr > COALESCE(ur, 0) THEN ka END FROM (
          SELECT kr, ka, (SELECT MAX(u.rowid) FROM turns u WHERE u.conversation_id = c.id
                            AND (u.client_request_id IS NULL OR NOT {kw_u})) AS ur
            FROM (SELECT k.rowid AS kr, COALESCE(k.completed_at, k.created_at) AS ka FROM turns k
                   WHERE k.conversation_id = c.id AND {kw_k} AND k.status IN ('completed','completed_fallback')
                   ORDER BY k.rowid DESC LIMIT 1))) AS keep_warm_replied_at
     FROM conversations c
     JOIN turns t ON t.id = (SELECT id FROM turns WHERE conversation_id = c.id AND status != 'queued'
                              AND NOT (status = 'failed' AND delivery = 'failed')
                              AND (client_request_id IS NULL OR NOT {kw_t})
                              ORDER BY created_at DESC, rowid DESC LIMIT 1)"
    )
});

type LastTurnRow = (String, String, Option<String>, Option<String>, Option<String>, Option<String>, Option<i64>, i64, Option<String>);

fn last_turn_of(row: LastTurnRow) -> (String, LastTurn) {
    let (bot, status, completed_at, kept_warm_at, compacted_at, system_compacted_at, cache_ttl_secs, skip, replied_at) = row;
    (bot, LastTurn { status, completed_at, kept_warm_at, keep_warm_skip: skip != 0, keep_warm_replied_at: replied_at, compacted_at, system_compacted_at, cache_ttl_secs })
}

/// 每顆 bot 最近一筆送出去的回合，一次讀完（`/api/state` 用，免得逐顆查）。
/// 軟刪的 bot 不算：呼叫端只看活著的 bot，而對話絕大多數屬於軟刪 bot（2026-11-26 實測 2218 段中只有 68 段是活的），
/// 每段都要跑好幾個子查詢，全算的話 `/api/state` 光這裡就 400–530 ms。
pub async fn last_turns_by_bot(pool: &SqlitePool) -> anyhow::Result<HashMap<String, LastTurn>> {
    let sql = format!("{} WHERE c.bot_id NOT IN (SELECT id FROM bots WHERE deleted_at IS NOT NULL)", *LAST_TURN_SQL);
    let rows: Vec<LastTurnRow> = sqlx::query_as(&sql).fetch_all(pool).await?;
    Ok(rows.into_iter().map(last_turn_of).collect())
}

/// 單顆 bot 的 [`last_turns_by_bot`]（`bot_status` 事件用）。
pub async fn last_turn_for_bot(pool: &SqlitePool, bot_id: &str) -> anyhow::Result<Option<LastTurn>> {
    let row: Option<LastTurnRow> = sqlx::query_as(&format!("{} WHERE c.bot_id = ?", *LAST_TURN_SQL)).bind(bot_id).fetch_optional(pool).await?;
    Ok(row.map(|r| last_turn_of(r).1))
}

#[cfg(test)]
mod tests {
    use super::*;

    const NOW: &str = "2026-10-04T12:00:00.000Z";

    fn done(at: &str) -> LastTurn {
        LastTurn { status: "completed".into(), completed_at: Some(at.into()), kept_warm_at: None, ..Default::default() }
    }

    #[test]
    fn ttl_is_an_hour_for_claude_and_agy_and_none_for_codex_and_grok() {
        assert_eq!(ttl_secs("claude"), Some(3600));
        assert_eq!(ttl_secs("agy"), Some(3600));
        assert_eq!(ttl_secs("codex"), None, "codex 的 cache 不會因閒置冷掉");
        assert!(never_cools("codex") && !never_cools("claude") && !never_cools("grok"));
        assert_eq!(ttl_secs("grok"), None);
    }

    #[test]
    fn agy_transcript_time_only_moves_forward() {
        on_agy_transcript("agy-run-1", "2026-10-04T10:00:00.000Z");
        on_agy_transcript("agy-run-1", "2026-10-04T09:00:00.000Z");
        assert_eq!(statusline_at("agy-run-1").as_deref(), Some("2026-10-04T10:00:00.000Z"), "舊紀錄不倒退");
        on_agy_transcript("agy-run-1", "2026-10-04T10:05:00.000Z");
        assert_eq!(statusline_at("agy-run-1").as_deref(), Some("2026-10-04T10:05:00.000Z"));
    }

    #[test]
    fn takes_the_latest_of_turn_statusline_and_blocked() {
        let t = done("2026-10-04T11:00:00.000Z");
        assert_eq!(
            derive("claude", Some("idle"), None, Some(&t), Some("2026-10-04T19:10:00+08:00"), NOW).as_deref(),
            Some("2026-10-04T11:10:00.000Z")
        );
        assert_eq!(
            derive("claude", Some("idle"), None, Some(&t), Some("2026-10-04T10:00:00.000Z"), NOW).as_deref(),
            Some("2026-10-04T11:00:00.000Z")
        );
        let since = Some("2026-10-04T11:30:00.000Z");
        assert_eq!(derive("codex", Some("blocked"), since, Some(&t), None, NOW).as_deref(), Some("2026-10-04T11:30:00.000Z"));
        assert_eq!(derive("codex", Some("idle"), since, Some(&t), None, NOW).as_deref(), Some("2026-10-04T11:00:00.000Z"));
        assert_eq!(derive("claude", Some("idle"), None, None, None, NOW), None);
    }

    #[test]
    fn a_turn_in_progress_is_hot() {
        assert_eq!(derive("claude", Some("working"), None, Some(&done("2026-10-04T08:00:00.000Z")), None, NOW).as_deref(), Some(NOW));
        let in_flight = LastTurn { status: "in_flight".into(), completed_at: None, kept_warm_at: None, ..Default::default() };
        assert_eq!(derive("codex", Some("idle"), None, Some(&in_flight), None, NOW).as_deref(), Some(NOW));
    }

    #[test]
    fn grok_never_carries_a_countdown() {
        assert_eq!(derive("grok", Some("working"), None, Some(&done(NOW)), Some(NOW), NOW), None);
        let mut run = serde_json::json!({"id": "r-grok", "agent_status": "idle"});
        annotate(&mut run, "grok", Some(&done(NOW)));
        assert!(run["last_api_at"].is_null() && run["cache_ttl_secs"].is_null());
        let mut none = Value::Null;
        annotate(&mut none, "claude", Some(&done(NOW)));
        assert!(none.is_null());
    }

    #[test]
    fn annotate_adds_both_fields_for_claude() {
        let mut run = serde_json::json!({"id": "r-annotate", "agent_status": "idle"});
        annotate(&mut run, "claude", Some(&done("2026-10-04T11:00:00Z")));
        assert_eq!(run["last_api_at"], "2026-10-04T11:00:00.000Z");
        assert_eq!(run["cache_ttl_secs"], 3600);
        assert_eq!((&run["keep_warm_skip"], &run["keep_warm_replied_at"], &run["cache_kept_warm_at"]), (&false.into(), &Value::Null, &Value::Null));
        let t = LastTurn { keep_warm_skip: true, keep_warm_replied_at: Some("2026-10-04T11:30:00.000Z".into()), ..done("2026-10-04T11:00:00Z") };
        annotate(&mut run, "claude", Some(&t));
        assert_eq!((&run["keep_warm_skip"], &run["keep_warm_replied_at"]), (&true.into(), &"2026-10-04T11:30:00.000Z".into()));
    }

    #[test]
    fn both_crid_prefixes_are_keep_warm() {
        assert!(is_keep_warm_crid("keep-warm:2026-10-04T11:00:00.000Z"));
        assert!(is_keep_warm_crid("keepalive:2026-10-04T11:00:00.000Z"), "改名前寫進 DB 的舊資料");
        assert!(!is_keep_warm_crid("web-1234") && !is_keep_warm_crid(""));
    }

    #[test]
    fn statusline_counts_only_when_the_api_fingerprint_moves() {
        let a = r#"{"cost":{"total_api_duration_ms":100},"context_window":{"total_output_tokens":5},"status_line":"x"}"#;
        let redraw = r#"{"cost":{"total_api_duration_ms":100},"context_window":{"total_output_tokens":5},"session_name":"改名"}"#;
        let b = r#"{"cost":{"total_api_duration_ms":180},"context_window":{"total_output_tokens":9}}"#;
        let run = "r-statusline-fp";
        assert!(!on_statusline(run, None, Some(a), "2026-10-04T11:00:00.000Z"));
        assert!(!on_statusline(run, Some(a), Some(redraw), "2026-10-04T11:01:00.000Z"));
        assert_eq!(statusline_at(run), None);
        assert!(on_statusline(run, Some(redraw), Some(b), "2026-10-04T11:02:00.000Z"));
        assert_eq!(statusline_at(run).as_deref(), Some("2026-10-04T11:02:00.000Z"));
        assert!(!on_statusline("r-statusline-empty", Some("{}"), Some(r#"{"model":{}}"#), NOW));
    }

    #[tokio::test]
    async fn last_turn_skips_queued_and_picks_the_newest() {
        let pool = SqlitePool::connect("sqlite::memory:").await.unwrap();
        sqlx::query(
            "CREATE TABLE conversations (id TEXT PRIMARY KEY, bot_id TEXT NOT NULL);
             CREATE TABLE turns (id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL, status TEXT NOT NULL,
                                 created_at TEXT NOT NULL, completed_at TEXT, client_request_id TEXT, delivery TEXT NOT NULL DEFAULT 'pending', cache_ttl_secs INTEGER NOT NULL DEFAULT 300);
             CREATE TABLE messages (id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL, role TEXT NOT NULL,
                                    content TEXT NOT NULL, created_at TEXT NOT NULL, turn_id TEXT);
             CREATE TABLE keep_warm_skip (bot_id TEXT PRIMARY KEY, since TEXT NOT NULL);
             CREATE TABLE bots (id TEXT PRIMARY KEY, deleted_at TEXT);
             INSERT INTO bots VALUES ('b1',NULL),('b7','2026-10-04T09:00:00.000Z');
             INSERT INTO conversations VALUES ('c1','b1'),('c2','b2'),('c3','b3'),('c4','b4'),('c5','b5'),('c6','b6'),('c7','b7');
             INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
               ('t7x','c7','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL);
             INSERT INTO keep_warm_skip VALUES ('b4','2026-10-04T11:30:00.000Z');
             -- 「之後」以寫入順序（rowid）判：t3 要排在 k1 後面插入。
             INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
               ('t1','c1','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
               ('t2','c1','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:04:00.000Z',NULL),
               ('t4','c2','in_flight','2026-10-04T11:50:00.000Z',NULL,NULL),
               ('t5','c3','queued','2026-10-04T11:50:00.000Z',NULL,NULL),
               ('k1','c1','completed','2026-10-04T11:20:00.000Z','2026-10-04T11:21:00.000Z','keepalive:2026-10-04T11:04:00.000Z'),
               ('k2','c1','failed','2026-10-04T11:40:00.000Z','2026-10-04T11:40:01.000Z','keepalive:x'),
               ('t3','c1','queued','2026-10-04T11:30:00.000Z',NULL,NULL),
               ('k3','c3','in_flight','2026-10-04T11:50:00.000Z',NULL,'keepalive:y'),
               ('t6','c4','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
               ('k4','c4','completed','2026-10-04T11:20:00.000Z','2026-10-04T11:21:00.000Z','keep-warm:2026-10-04T10:05:00.000Z'),
               ('t7','c5','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
               ('k5','c5','completed','2026-10-04T11:20:00.000Z','2026-10-04T11:21:00.000Z','keep-warm:z'),
               ('t8','c5','completed','2026-10-04T11:30:00.000Z','2026-10-04T11:31:00.000Z',NULL),
               ('t9','c6','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
               ('k6a','c6','completed','2026-10-04T10:58:00.000Z','2026-10-04T10:59:00.000Z','keep-warm:a'),
               ('t10','c6','completed','2026-10-04T12:00:00.000Z','2026-10-04T12:01:00.000Z',NULL),
               ('k6b','c6','completed','2026-10-04T12:58:00.000Z','2026-10-04T12:59:00.000Z','keep-warm:b');
             INSERT INTO messages (id, conversation_id, role, content, created_at) VALUES ('m1','c2','system','主力 cache 到點壓縮：cache 年齡已 115 分鐘','2026-10-04T11:55:00.000Z'),
                                        ('m2','c1','assistant','主力熱壓：不是系統訊息','2026-10-04T11:59:00.000Z'),
                                        ('m3','c5','system','主力熱壓：cache 年齡已 111 分鐘','2026-10-04T11:45:00.000Z'),
                                        ('m4','c6','system','主力熱壓：cache 年齡已 111 分鐘','2026-10-04T11:45:00.000Z');",
        )
        .execute(&pool)
        .await
        .unwrap();
        let all = last_turns_by_bot(&pool).await.unwrap();
        let b1 = LastTurn { kept_warm_at: Some("2026-10-04T11:21:00.000Z".into()), cache_ttl_secs: Some(300), ..done("2026-10-04T11:04:00.000Z") };
        assert_eq!(all.get("b1"), Some(&b1));
        assert_eq!(all.get("b2").map(|t| (t.status.as_str(), t.kept_warm_at.as_deref())), Some(("in_flight", None)));
        assert!(!all.contains_key("b3"));
        assert!(!all.contains_key("b7"), "軟刪的 bot 不算");
        assert_eq!(b1.keep_warm_replied_at, None);
        let b4 = all.get("b4").unwrap();
        assert_eq!(b4.keep_warm_replied_at.as_deref(), Some("2026-10-04T11:21:00.000Z"));
        assert_eq!(b4.kept_warm_at.as_deref(), Some("2026-10-04T11:21:00.000Z"), "新前綴 keep-warm: 一樣算保溫時間");
        assert!(b4.keep_warm_skip && !b1.keep_warm_skip, "keep_warm_skip 表有列才算「不用保溫」");
        let b5 = all.get("b5").unwrap();
        assert_eq!((b5.keep_warm_replied_at.as_deref(), b5.completed_at.as_deref()), (None, Some("2026-10-04T11:31:00.000Z")));
        assert_eq!(b5.kept_warm_at, None, "熱壓（11:45）比保溫（11:21）晚：熱壓後視為涼掉，保溫不再算");
        assert_eq!(all.get("b6").and_then(|t| t.kept_warm_at.as_deref()), Some("2026-10-04T12:59:00.000Z"));
        assert_eq!(last_turn_for_bot(&pool, "b1").await.unwrap(), Some(b1));
        assert_eq!(last_turn_for_bot(&pool, "b3").await.unwrap(), None);
    }

    async fn bare_pool() -> SqlitePool {
        let pool = SqlitePool::connect("sqlite::memory:").await.unwrap();
        sqlx::query(
            "CREATE TABLE conversations (id TEXT PRIMARY KEY, bot_id TEXT NOT NULL);
             CREATE TABLE turns (id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL, status TEXT NOT NULL,
                                 created_at TEXT NOT NULL, completed_at TEXT, client_request_id TEXT, delivery TEXT NOT NULL DEFAULT 'pending', cache_ttl_secs INTEGER NOT NULL DEFAULT 300);
             CREATE TABLE messages (id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL, role TEXT NOT NULL,
                                    content TEXT NOT NULL, created_at TEXT NOT NULL, turn_id TEXT);
             CREATE TABLE keep_warm_skip (bot_id TEXT PRIMARY KEY, since TEXT NOT NULL);
             INSERT INTO conversations VALUES ('c','b');",
        )
        .execute(&pool)
        .await
        .unwrap();
        pool
    }

    /// 同一毫秒建立的兩筆回合：ULID 字典序不保證等於寫入順序，第二鍵要用 `rowid`（同 `native_resume_plan`）。
    #[tokio::test]
    async fn same_millisecond_turns_are_ordered_by_insertion_not_ulid() {
        let pool = bare_pool().await;
        sqlx::query(
            "INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
               ('tz','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:01:00.000Z',NULL),
               ('ta','c','failed','2026-10-04T11:00:00.000Z','2026-10-04T11:02:00.000Z',NULL);",
        )
        .execute(&pool)
        .await
        .unwrap();
        let last = last_turn_for_bot(&pool, "b").await.unwrap().unwrap();
        assert_eq!((last.status.as_str(), last.completed_at.as_deref()), ("failed", Some("2026-10-04T11:02:00.000Z")));
    }

    #[tokio::test]
    async fn a_compact_command_turn_without_a_note_stops_the_countdown() {
        let pool = bare_pool().await;
        sqlx::query(
            "INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
               ('t0','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
               ('t1','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:00:30.000Z',NULL);
             INSERT INTO messages (id, conversation_id, role, content, created_at, turn_id) VALUES
               ('u1','c','user',' /compact ','2026-10-04T11:00:00.000Z','t1');",
        )
        .execute(&pool)
        .await
        .unwrap();
        let last = last_turn_for_bot(&pool, "b").await.unwrap().unwrap();
        assert_eq!(last.compacted_at.as_deref(), Some("2026-10-04T11:00:30.000Z"));
        let mut run = serde_json::json!({"id": "r-agy-compact", "agent_status": "idle"});
        annotate(&mut run, "agy", Some(&last));
        assert_eq!(run["cache_compacted"], true, "agy 的 /compact 不留系統說明，回合本身就是壓縮的記號");

        sqlx::query(
            "INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
               ('t2','c','completed','2026-10-04T11:10:00.000Z','2026-10-04T11:12:00.000Z',NULL);
             INSERT INTO messages (id, conversation_id, role, content, created_at, turn_id) VALUES
               ('u2','c','user','/compactness 是什麼','2026-10-04T11:10:00.000Z','t2');",
        )
        .execute(&pool)
        .await
        .unwrap();
        let last = last_turn_for_bot(&pool, "b").await.unwrap().unwrap();
        assert_eq!(last.compacted_at, None, "不是 /compact 指令的回合不算壓縮");
    }

    /// 手動 `/compact` 與熱壓：壓縮晚於最後一次活動 → 倒數停（`cache_compacted`）；壓縮後有新回合 → 恢復；codex 不帶。
    #[tokio::test]
    async fn compaction_stops_the_countdown_until_a_new_turn() {
        let pool = bare_pool().await;
        sqlx::query(
            "INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
               ('t0','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
               ('k','c','completed','2026-10-04T11:30:00.000Z','2026-10-04T11:31:00.000Z','keep-warm:a');
             INSERT INTO messages (id, conversation_id, role, content, created_at) VALUES ('m1','c','system','手動 /compact：200K tokens → 摘要 10K tokens','2026-10-04T11:00:00.000Z');",
        )
        .execute(&pool)
        .await
        .unwrap();
        let last = last_turn_for_bot(&pool, "b").await.unwrap().unwrap();
        assert_eq!(last.compacted_at.as_deref(), Some("2026-10-04T11:00:00.000Z"));
        let mut run = serde_json::json!({"id": "r-compact", "agent_status": "idle"});
        annotate(&mut run, "claude", Some(&last));
        assert_eq!(run["cache_compacted"], true, "手動壓縮（11:00）晚於最後活動（10:05），保溫回合不算");
        let mut codex = serde_json::json!({"id": "r-compact-codex", "agent_status": "idle"});
        annotate(&mut codex, "codex", Some(&last));
        assert_eq!(codex["cache_compacted"], false, "codex 沒有倒數");

        sqlx::query("INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES ('t1','c','completed','2026-10-04T11:10:00.000Z','2026-10-04T11:12:00.000Z',NULL)")
            .execute(&pool)
            .await
            .unwrap();
        let last = last_turn_for_bot(&pool, "b").await.unwrap().unwrap();
        assert_eq!(last.compacted_at, None);
        annotate(&mut run, "claude", Some(&last));
        assert_eq!(run["cache_compacted"], false);

        let working = LastTurn { compacted_at: Some("2026-10-04T11:00:00.000Z".into()), ..done("2026-10-04T10:05:00.000Z") };
        let mut busy = serde_json::json!({"id": "r-compact-busy", "agent_status": "working"});
        annotate(&mut busy, "claude", Some(&working));
        assert_eq!(busy["cache_compacted"], false);
    }

    /// 熱壓（`主力熱壓：`）也會停倒數，跟手動 `/compact` 一樣。
    #[tokio::test]
    async fn a_warm_compaction_note_stops_the_countdown_too() {
        let pool = bare_pool().await;
        sqlx::query(
            "INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
               ('t0','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL);
             INSERT INTO messages (id, conversation_id, role, content, created_at) VALUES ('m1','c','system','主力熱壓：cache 年齡已 58 分鐘，自動送出 /compact（熱壓）','2026-10-04T11:00:00.000Z');",
        )
        .execute(&pool)
        .await
        .unwrap();
        let last = last_turn_for_bot(&pool, "b").await.unwrap().unwrap();
        assert_eq!(last.compacted_at.as_deref(), Some("2026-10-04T11:00:00.000Z"));
        let mut run = serde_json::json!({"id": "r-warm", "agent_status": "idle"});
        annotate(&mut run, "claude", Some(&last));
        assert_eq!(run["cache_compacted"], true);
    }

    /// 系統壓縮（閒置、自動、不明）不停倒數：快取計時起點移到壓縮完成。
    #[tokio::test]
    async fn system_compaction_moves_the_clock_without_stopping_the_countdown() {
        let pool = bare_pool().await;
        sqlx::query(
            "INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
               ('t0','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL);
             INSERT INTO messages (id, conversation_id, role, content, created_at) VALUES ('m1','c','system','Claude 閒置壓縮：200K tokens → 摘要 10K tokens','2026-10-04T11:00:00.000Z');",
        )
        .execute(&pool)
        .await
        .unwrap();
        let last = last_turn_for_bot(&pool, "b").await.unwrap().unwrap();
        assert_eq!(last.compacted_at, None, "系統壓縮不是 compacted");
        assert_eq!(last.system_compacted_at.as_deref(), Some("2026-10-04T11:00:00.000Z"));
        let mut idle = serde_json::json!({"id": "r-sys-idle", "agent_status": "idle"});
        annotate(&mut idle, "claude", Some(&last));
        assert_eq!(idle["cache_compacted"], false, "閒置系統壓縮：倒數照常");
        assert_eq!(idle["last_api_at"], "2026-10-04T11:00:00.000Z", "計時從壓縮完成起算");
    }

    /// 回合中自動壓縮（`wCCA:pNT`）：壓縮說明在回合裡，壓縮後 22ms 回合完成，倒數從完成時間起算、不停。
    #[tokio::test]
    async fn an_in_turn_auto_compaction_counts_from_the_turn_end() {
        for note in ["Claude 自動壓縮（context 快滿）：180K tokens → 摘要 12K tokens", "Claude 壓縮了對話。", "Claude 閒置壓縮：200K tokens"] {
            let pool = bare_pool().await;
            sqlx::query(&format!(
                "INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
                   ('t1','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:00:10.022Z',NULL);
                 INSERT INTO messages (id, conversation_id, role, content, created_at) VALUES ('m1','c','system','{note}','2026-10-04T11:00:10.000Z');"
            ))
            .execute(&pool)
            .await
            .unwrap();
            let last = last_turn_for_bot(&pool, "b").await.unwrap().unwrap();
            assert_eq!(last.compacted_at, None, "{note}");
            let mut run = serde_json::json!({"id": "r-auto", "agent_status": "idle"});
            annotate(&mut run, "claude", Some(&last));
            assert_eq!(run["cache_compacted"], false, "{note}");
            assert_eq!(run["last_api_at"], "2026-10-04T11:00:10.022Z", "{note}：回合完成時間起算");
        }
    }

    #[tokio::test]
    async fn keep_warm_reply_then_same_millisecond_user_turn_clears_the_badge() {
        let pool = bare_pool().await;
        sqlx::query(
            "INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
               ('t0','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
               ('k','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:01:00.000Z','keep-warm:a'),
               ('u','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:02:00.000Z',NULL);",
        )
        .execute(&pool)
        .await
        .unwrap();
        let last = last_turn_for_bot(&pool, "b").await.unwrap().unwrap();
        assert_eq!(last.keep_warm_replied_at, None);
    }

    /// #1284：一個字都沒送進 CLI 的回合（撤回排隊、退避用完：status=failed、delivery=failed）不是 API 活動，
    /// 它的 `completed_at` 是收掉的時間，不是模型回話的時間；被它蓋住的那一輪（x）要照常算。
    #[tokio::test]
    async fn a_turn_that_never_reached_the_cli_is_not_the_last_activity() {
        let pool = bare_pool().await;
        sqlx::query(
            "INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id, delivery) VALUES
               ('x','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T13:00:00.000Z',NULL,'ok'),
               ('y','c','failed','2026-10-04T10:05:00.000Z','2026-10-04T10:06:00.000Z',NULL,'failed');",
        )
        .execute(&pool)
        .await
        .unwrap();
        let last = last_turn_for_bot(&pool, "b").await.unwrap().unwrap();
        assert_eq!((last.status.as_str(), last.completed_at.as_deref()), ("completed", Some("2026-10-04T13:00:00.000Z")));

        sqlx::query("UPDATE turns SET delivery = 'ok' WHERE id = 'y'").execute(&pool).await.unwrap();
        let last = last_turn_for_bot(&pool, "b").await.unwrap().unwrap();
        assert_eq!((last.status.as_str(), last.completed_at.as_deref()), ("failed", Some("2026-10-04T10:06:00.000Z")));
    }

    #[tokio::test]
    async fn user_turn_then_same_millisecond_keep_warm_reply_keeps_the_badge() {
        let pool = bare_pool().await;
        sqlx::query(
            "INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
               ('t0','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
               ('u','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:02:00.000Z',NULL),
               ('k','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:01:00.000Z','keep-warm:a');",
        )
        .execute(&pool)
        .await
        .unwrap();
        let last = last_turn_for_bot(&pool, "b").await.unwrap().unwrap();
        assert_eq!(last.keep_warm_replied_at.as_deref(), Some("2026-10-04T11:01:00.000Z"));
    }

    #[test]
    fn claude_api_has_a_per_bot_ttl_and_tracks_activity() {
        assert_eq!(ttl_secs_for("claude-api", None), Some(300), "預設 5 分鐘");
        assert_eq!(ttl_secs_for("claude-api", Some(300)), Some(300));
        assert_eq!(ttl_secs_for("claude-api", Some(3600)), Some(3600));
        assert_eq!(ttl_secs_for("claude-api", Some(999)), Some(300), "不認得的值回預設");
        assert_eq!(ttl_secs_for("claude", Some(300)), Some(3600), "其他 kind 不受 bot 設定影響");
        assert_eq!(ttl_secs_for("codex", Some(3600)), None);
        assert_eq!(ttl_secs("claude-api"), None);

        let t = LastTurn { cache_ttl_secs: Some(3600), ..done("2026-10-04T11:58:00.000Z") };
        let mut run = serde_json::json!({"agent_status": "idle"});
        annotate(&mut run, "claude-api", Some(&t));
        assert_eq!(run["cache_ttl_secs"], 3600);
        assert_eq!(run["last_api_at"], "2026-10-04T11:58:00.000Z", "最後活動＝最近回合完成時間");
        let mut five = serde_json::json!({"agent_status": "idle"});
        annotate(&mut five, "claude-api", Some(&done("2026-10-04T11:58:00.000Z")));
        assert_eq!(five["cache_ttl_secs"], 300);
        let mut busy = serde_json::json!({"agent_status": "working"});
        let working = LastTurn { status: "in_flight".into(), cache_ttl_secs: Some(300), ..Default::default() };
        annotate(&mut busy, "claude-api", Some(&working));
        assert!(busy["last_api_at"].as_str().is_some());
    }
}
