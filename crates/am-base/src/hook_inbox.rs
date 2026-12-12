//! Hook 的耐久收件匣（issue #70）。
//!
//! 以前 `POST /hook/{provider}` 是「驗 token → 丟背景 → 立刻回 200」：daemon 在回了 200 之後、
//! 背景處理完之前掛掉，那則事件就等於從來沒發生過。今天「Stop hook 沒來、turn 卡在 in_flight」
//! 那一類問題的根部就在這個空窗。遠端 spool 更直接：drain 的 ssh 腳本讀完就把遠端**唯一**那份
//! 副本刪掉，位元組還沒寫進本機任何地方（§11.4.3）。
//!
//! 這裡把**耐久收下**與**語意處理**分開：
//!
//! ```text
//! 本機 HTTP：  INSERT hook_events → COMMIT → 200      → worker → process()
//! 遠端 spool： claim（只讀不刪）→ INSERT → COMMIT → 刪遠端 → worker → process()
//! ```
//!
//! 換來三件事：
//! - `200` 代表「已經寫進 `hook_events`」。寫不進去就**不回 200**，送端（`hook_cmd::inner`）看到
//!   非 2xx 會把同一份 body 追加到 `hook-spool.jsonl`，之後由 replay 補回來——那就是重試的路。
//! - 遠端那份被刪掉時，本機一定已經 commit。
//! - `process_locked` 失敗不再等於事件消失：列還在，`attempts` / `last_error` 留著，worker 會再試。
//!
//! **StatusLine 不走這裡。** 它是「最新的贏」的單槽訊號：遠端寫的是 `hook-status.json`，
//! `setup.rs` 的腳本裡就寫明「never the spool, which is a queue」；本機送端 `statusline_cmd`
//! 是 fire-and-forget，根本不看回應也不會重送（「下一次重繪本來就更新」）。每次重繪都寫一列進 DB
//! 只會換來大量寫入，換不到任何保證——掉一格的代價就是晚一次重繪。

use crate::db;
use crate::hook_body::HookBody;
use anyhow::Result;
use sqlx::SqlitePool;
use sha2::{Digest, Sha256};
use std::time::Duration;

/// 這一列是從哪條路收下的（只作診斷用，不影響處理）。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Source {
    /// `POST /hook/{provider}`
    Http,
    /// 本機 `hook-spool.jsonl` 重放
    Spool,
    /// 遠端 spool drain（§11.4.3）
    Remote,
}

impl Source {
    fn as_str(self) -> &'static str {
        match self {
            Source::Http => "http",
            Source::Spool => "spool",
            Source::Remote => "remote",
        }
    }
}

const SCHEMA: &str = r#"
CREATE TABLE IF NOT EXISTS hook_events (
  id TEXT PRIMARY KEY,
  bot_id TEXT NOT NULL,
  provider TEXT NOT NULL,
  -- http | spool | remote
  source TEXT NOT NULL,
  -- 同一則事件重送要得到同一把鑰匙（見 `dedupe_key`）。NULL＝認不出身份，一律收下。
  dedupe_key TEXT,
  -- 整個 HookBody，worker 直接反序列化回來走 §6.7。
  body_json TEXT NOT NULL,
  received_at TEXT NOT NULL,
  -- NULL＝還沒處理完。重啟後就是靠這個欄位把上一輪沒做完的補回來。
  processed_at TEXT,
  attempts INTEGER NOT NULL DEFAULT 0,
  last_error TEXT,
  -- 失敗退避：早於這個時間不再試。
  next_attempt_at TEXT
);
"#;

/// 可重入：只有 `CREATE ... IF NOT EXISTS`，沒有 ALTER（這張表是新的，不必補舊欄位）。
pub async fn migrate(pool: &SqlitePool) -> Result<()> {
    for stmt in SCHEMA.split(";\n") {
        let s = stmt.trim();
        if !s.is_empty() {
            sqlx::query(s).execute(pool).await?;
        }
    }
    for stmt in [
        "CREATE INDEX IF NOT EXISTS hook_events_pending ON hook_events(processed_at, next_attempt_at)",
        "CREATE UNIQUE INDEX IF NOT EXISTS hook_events_dedupe
           ON hook_events(bot_id, dedupe_key) WHERE dedupe_key IS NOT NULL",
    ] {
        sqlx::query(stmt).execute(pool).await?;
    }
    Ok(())
}

/// 這則 hook 的身份：**同一則重送要得到同一把鑰匙，兩則不同的事件不可以撞在一起。**
///
/// 主體不把整個 payload 放進索引（可到 1 MiB）；只有缺少事件 ID 的幾種 hook 會附固定長度的 payload 指紋。
///
/// 一般事件用「送端蓋的時間 ＋ 事件名 ＋ session ＋ turn」。`PostToolUse` 再帶 `tool_use_id`，
/// `SubagentStart`／`SubagentStop` 再帶 `agent_id`，因為同一秒、同一回合可以有多個這類事件。
/// 舊版或手寫 body 缺少這些 ID 時，以完整 payload 的 SHA-256 指紋作區別；原 body 重送仍得到同一把鑰匙。
///
/// `received_at` 是送端蓋的（`hook_cmd` 到毫秒、遠端 `hook.sh` 到秒），不是收到的時間——用收到的時間
/// 當鑰匙，重送就永遠是新的一列，去重會完全失效。
fn string_field(payload: &serde_json::Value, keys: &[&str]) -> String {
    for k in keys {
        if let Some(v) = payload.get(*k).and_then(|v| v.as_str()) {
            if !v.is_empty() {
                return v.to_string();
            }
        }
    }
    String::new()
}

/// 舊版 key 格式。`accept` 用它比對升級前已收進來的目標事件，避免把舊列的重送再處理一次。
fn legacy_dedupe_key(body: &HookBody) -> Option<String> {
    let p = &body.payload;
    let received = body.received_at.as_deref().unwrap_or("");
    if received.is_empty() {
        return None;
    }
    let event = string_field(p, &["hook_event_name", "hookEventName", "type"]);
    let session = string_field(p, &["session_id", "sessionId", "thread-id"]);
    let turn = string_field(p, &["prompt_id", "promptId", "turn-id", "turnId", "turn_id"]);
    Some(format!("{}|{}|{}|{}|{}", body.provider, received, event, session, turn))
}

/// 判斷是否為 codex 的回合完成事件（legacy notify 或新 Stop）。
fn is_codex_completion(body: &HookBody) -> Option<(String, String)> {
    if body.provider != "codex" {
        return None;
    }
    let p = &body.payload;
    let is_active_stop = p
        .get("stop_hook_active")
        .or_else(|| p.get("stopHookActive"))
        .and_then(|v| v.as_bool())
        .unwrap_or(false);
    if is_active_stop {
        return None;
    }

    let ty = p.get("type").and_then(|v| v.as_str()).unwrap_or("");
    let ev = p
        .get("hook_event_name")
        .or_else(|| p.get("hookEventName"))
        .and_then(|v| v.as_str())
        .unwrap_or("");

    let is_complete = (ty == "agent-turn-complete") || ev.eq_ignore_ascii_case("stop");
    if !is_complete {
        return None;
    }

    let session = string_field(p, &["session_id", "sessionId", "thread-id"]);
    let turn = string_field(p, &["turn_id", "turnId", "turn-id", "prompt_id", "promptId"]);
    if session.is_empty() || turn.is_empty() {
        return None;
    }
    Some((session, turn))
}

fn event_discriminator(body: &HookBody) -> Option<String> {
    let p = &body.payload;
    let event = string_field(p, &["hook_event_name", "hookEventName", "type"]);
    if body.provider == "muse" {
        let field = match event.as_str() {
            "Stop" if p.get("stop_hook_active").and_then(serde_json::Value::as_bool) != Some(true) => Some("last_assistant_message"),
            "UserPromptSubmit" => Some("prompt"),
            _ => None,
        };
        if let Some(field) = field {
            let text = p.get(field).and_then(serde_json::Value::as_str).unwrap_or_default();
            return Some(format!("{field}-sha256:{:x}", Sha256::digest(text.as_bytes())));
        }
    }
    let (label, keys) = match event.as_str() {
        "PostToolUse" => ("tool_use_id", &["tool_use_id", "toolUseId"][..]),
        "SubagentStart" | "SubagentStop" => ("agent_id", &["agent_id", "agentId"][..]),
        _ => return None,
    };
    let id = string_field(p, keys);
    if !id.is_empty() {
        return Some(format!("{label}:{id}"));
    }
    let payload = serde_json::to_vec(p).ok()?;
    Some(format!("payload-sha256:{:x}", Sha256::digest(payload)))
}

pub fn dedupe_key(body: &HookBody) -> Option<String> {
    if let Some((session, turn)) = is_codex_completion(body) {
        return Some(format!("codex|completed|{}:{}", session.len(), session) + &format!(":{}:{}", turn.len(), turn));
    }
    if body.provider == "muse" && body.payload.get("hook_event_name").and_then(serde_json::Value::as_str) == Some("Stop")
        && body.payload.get("stop_hook_active").and_then(serde_json::Value::as_bool) != Some(true)
    {
        let session = string_field(&body.payload, &["session_id"]);
        let turn = string_field(&body.payload, &["prompt_id", "turn_id"]);
        if !session.is_empty() && !turn.is_empty() {
            return Some(format!("muse|stop|{}:{session}|{}:{turn}|{}", session.len(), turn.len(), event_discriminator(body)?));
        }
    }
    let base = legacy_dedupe_key(body)?;
    Some(match event_discriminator(body) {
        Some(discriminator) => format!("{base}|{discriminator}"),
        None => base,
    })
}

/// 收下的結果。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Accepted {
    /// 新的一列。
    Stored,
    /// 同一把鑰匙已經在收件匣裡了——這是**重送**，不是第二則事件。
    Duplicate,
}

impl Accepted {
    pub fn is_new(self) -> bool {
        self == Accepted::Stored
    }
}

/// 寫進收件匣並 commit。回傳成功＝這則事件已經耐久收下，呼叫端可以回 200 / 刪遠端副本了。
///
/// 重送（同 `dedupe_key`）走 `INSERT OR IGNORE`：不是錯誤，也不會變成第二列——呼叫端照樣回 200，
/// 因為那則事件的確已經在收件匣裡。
pub async fn accept(pool: &SqlitePool, body: &HookBody, source: Source) -> Result<Accepted> {
    let normalized;
    let body = if body.provider == "muse" {
        let mut b = body.clone();
        crate::muse_hook::normalize(&mut b.payload);
        normalized = b;
        &normalized
    } else {
        body
    };
    let key = dedupe_key(body);
    if let (Some(legacy_key), Some(discriminator)) = (legacy_dedupe_key(body), event_discriminator(body)) {
        let old_body: Option<String> = sqlx::query_scalar(
            "SELECT body_json FROM hook_events WHERE bot_id = ? AND dedupe_key = ?",
        )
        .bind(&body.bot_id)
        .bind(legacy_key)
        .fetch_optional(pool)
        .await?;
        if let Some(old_body) = old_body {
            if let Ok(old_event) = serde_json::from_str::<HookBody>(&old_body) {
                if event_discriminator(&old_event).as_deref() == Some(discriminator.as_str()) {
                    return Ok(Accepted::Duplicate);
                }
            }
        }
    }
    let res = sqlx::query(
        "INSERT OR IGNORE INTO hook_events
           (id, bot_id, provider, source, dedupe_key, body_json, received_at, attempts)
         VALUES (?,?,?,?,?,?,?,0)",
    )
    .bind(db::ulid())
    .bind(&body.bot_id)
    .bind(&body.provider)
    .bind(source.as_str())
    .bind(&key)
    .bind(serde_json::to_string(body)?)
    .bind(body.received_at.clone().unwrap_or_else(db::now))
    .execute(pool)
    .await?;
    Ok(if res.rows_affected() == 0 { Accepted::Duplicate } else { Accepted::Stored })
}

/// 收件匣裡的一列（worker 用）。
#[derive(Debug, sqlx::FromRow)]
pub struct Pending {
    pub id: String,
    pub bot_id: String,
    pub body_json: String,
    pub attempts: i64,
}

/// 還沒處理、而且退避時間到了的列，**照寫入順序**（`rowid`）。
///
/// 第二鍵不是 `id`：`id` 是 ULID，同一毫秒內的亂數段不保證遞增，事件順序會偶爾翻過來
/// （a4605b2 在 `mission_events` 上就是被這個咬的）。`rowid` 就是寫入順序。
///
/// **同一顆 bot 的順序不能被失敗的列跳過**（#911）：同 bot 有更早、還沒處理、而且正在退避的列時，後面的列先不挑
/// （否則 Stop 先失敗、後來的 UserPromptSubmit 先跑，回合順序就翻了）。其他 bot 的列不受影響。
/// 更早但**已到期**的列不擋：它跟後面的列一起出現在這一批，由 runner 在同一顆 bot 內照順序處理。
pub async fn pending(pool: &SqlitePool, now: &str, limit: i64) -> Result<Vec<Pending>> {
    pending_excluding(pool, now, limit, &[], &[]).await
}

/// 同 [`pending`]，但略過 `exclude_bots` 裡的 bot（呼叫端已經有 task 在處理它們），也略過 `exclude_events` 裡的列
/// （已經交給別的 lane 在處理，例如撞題檢查，#1626）。
///
/// #1066：只取前 `limit` 列時，一顆卡住的 bot 的積壓會佔滿整批，其他 bot 的列永遠撈不到。
/// 忙碌的 bot 在 SQL 就排除，後面的列才會進到這一批；在途的列同理，否則它們會佔滿整批。
pub async fn pending_excluding(
    pool: &SqlitePool,
    now: &str,
    limit: i64,
    exclude_bots: &[String],
    exclude_events: &[String],
) -> Result<Vec<Pending>> {
    let exclude_bots = serde_json::to_string(exclude_bots)?;
    let exclude_events = serde_json::to_string(exclude_events)?;
    Ok(sqlx::query_as::<_, Pending>(
        "SELECT e.id, e.bot_id, e.body_json, e.attempts FROM hook_events e
         WHERE e.processed_at IS NULL AND (e.next_attempt_at IS NULL OR e.next_attempt_at <= ?)
           AND e.bot_id NOT IN (SELECT value FROM json_each(?))
           AND e.id NOT IN (SELECT value FROM json_each(?))
           AND NOT EXISTS (
             SELECT 1 FROM hook_events o
              WHERE o.bot_id = e.bot_id AND o.processed_at IS NULL AND o.rowid < e.rowid AND o.next_attempt_at > ?)
         ORDER BY e.rowid LIMIT ?",
    )
    .bind(now)
    .bind(exclude_bots)
    .bind(exclude_events)
    .bind(now)
    .bind(limit)
    .fetch_all(pool)
    .await?)
}

pub async fn mark_done(pool: &SqlitePool, id: &str) -> Result<()> {
    sqlx::query("UPDATE hook_events SET processed_at = ?, last_error = NULL WHERE id = ?")
        .bind(db::now())
        .bind(id)
        .execute(pool)
        .await?;
    Ok(())
}

/// 處理失敗：列留著、記下原因與退避時間，下一輪再試。**不刪、不標成處理完**——
/// 「`process_locked()` 暫時失敗不等於事件消失」就是靠這裡。
pub async fn mark_failed(pool: &SqlitePool, id: &str, attempts: i64, err: &str) -> Result<()> {
    let wait = backoff(attempts);
    let next = chrono::Utc::now() + chrono::Duration::from_std(wait).unwrap_or_default();
    sqlx::query("UPDATE hook_events SET attempts = ?, last_error = ?, next_attempt_at = ? WHERE id = ?")
        .bind(attempts)
        .bind(clip(err))
        .bind(next.to_rfc3339_opts(chrono::SecondsFormat::Millis, true))
        .bind(id)
        .execute(pool)
        .await?;
    Ok(())
}

/// 再試幾次都不會變好的列（body 根本解不開）：記下原因收掉，不要無限重試佔住佇列前面。
pub async fn mark_dead(pool: &SqlitePool, id: &str, err: &str) -> Result<()> {
    sqlx::query("UPDATE hook_events SET processed_at = ?, last_error = ? WHERE id = ?")
        .bind(db::now())
        .bind(clip(err))
        .bind(id)
        .execute(pool)
        .await?;
    Ok(())
}

fn clip(s: &str) -> String {
    const MAX: usize = 500;
    if s.len() <= MAX {
        return s.to_string();
    }
    let mut end = MAX;
    while end > 0 && !s.is_char_boundary(end) {
        end -= 1;
    }
    s[..end].to_string()
}

pub fn unparseable_body_reason() -> &'static str {
    "unparseable hook body"
}

/// 失敗次數 1、2、3…分別等 1s、2s、4s…，最多 256 秒。
fn backoff(attempts: i64) -> Duration {
    let exponent = attempts.saturating_sub(1).clamp(0, 8) as u32;
    let secs = 1u64 << exponent;
    Duration::from_secs(secs.min(300))
}

/// 處理完的列留多久。留著是為了「這則到底進來過沒有」查得到；久了沒人看，而且 hook 量很大。
const KEEP_PROCESSED: Duration = Duration::from_secs(24 * 3600);

pub async fn prune(pool: &SqlitePool) -> Result<()> {
    let cutoff = chrono::Utc::now() - chrono::Duration::from_std(KEEP_PROCESSED).unwrap_or_default();
    sqlx::query("DELETE FROM hook_events WHERE processed_at IS NOT NULL AND processed_at < ?")
        .bind(cutoff.to_rfc3339_opts(chrono::SecondsFormat::Millis, true))
        .execute(pool)
        .await?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    async fn pool() -> SqlitePool {
        let p = sqlx::sqlite::SqlitePoolOptions::new().max_connections(1).connect("sqlite::memory:").await.unwrap();
        migrate(&p).await.unwrap();
        p
    }

    fn body_with_payload(payload: serde_json::Value, at: &str) -> HookBody {
        HookBody {
            bot_id: "b1".into(),
            provider: "claude".into(),
            payload,
            received_at: Some(at.into()),
            truncated: false,
            run_id: None,
        }
    }

    fn body(prompt_id: &str, at: &str) -> HookBody {
        body_with_payload(json!({"hook_event_name": "Stop", "session_id": "s1", "prompt_id": prompt_id}), at)
    }

    #[tokio::test]
    async fn migrate_is_reentrant() {
        let p = pool().await;
        migrate(&p).await.unwrap();
        migrate(&p).await.unwrap();
        let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM hook_events").fetch_one(&p).await.unwrap();
        assert_eq!(n, 0);
    }

    /// 同一則重送不會變成兩列——這是 issue #70 的「duplicate hook 不造成 duplicate completion」
    /// 在收件匣這一層的保證。
    #[tokio::test]
    async fn the_same_event_sent_twice_is_stored_once() {
        let p = pool().await;
        let b = body("p1", "2026-09-17T12:00:00.000Z");
        assert_eq!(accept(&p, &b, Source::Http).await.unwrap(), Accepted::Stored);
        assert_eq!(accept(&p, &b, Source::Http).await.unwrap(), Accepted::Duplicate, "重送");
        assert_eq!(accept(&p, &b, Source::Spool).await.unwrap(), Accepted::Duplicate);
        let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM hook_events").fetch_one(&p).await.unwrap();
        assert_eq!(n, 1);
    }

    #[tokio::test]
    async fn muse_events_are_stored_claude_shaped_and_llm_calls_slimmed() {
        let p = pool().await;
        let mut stop = body_with_payload(json!({"hook_event_name": "Stop", "session_id": "s1", "turn_id": "t1"}), "2026-12-11T08:00:00Z");
        stop.provider = "muse".into();
        let mut call = body_with_payload(
            json!({"hook_event_name": "PostLLMCall", "session_id": "s1", "turn_id": "t1", "model": "m", "usage": {"input_tokens": 3}, "messages": ["big"], "options": {"x": 1}}),
            "2026-12-11T08:00:01Z",
        );
        call.provider = "muse".into();
        accept(&p, &stop, Source::Http).await.unwrap();
        accept(&p, &call, Source::Remote).await.unwrap();
        let rows: Vec<String> = sqlx::query_scalar("SELECT body_json FROM hook_events ORDER BY received_at").fetch_all(&p).await.unwrap();
        let stored: Vec<serde_json::Value> = rows.iter().map(|r| serde_json::from_str(r).unwrap()).collect();
        assert_eq!(stored[0]["payload"]["prompt_id"], "t1");
        assert_eq!(stored[1]["payload"], json!({"hook_event_name": "PostLLMCall", "session_id": "s1", "turn_id": "t1", "prompt_id": "t1", "model": "m", "usage": {"input_tokens": 3}}));
        let claude = body_with_payload(json!({"hook_event_name": "Stop", "session_id": "s2", "turn_id": "t2"}), "2026-12-11T08:00:02Z");
        accept(&p, &claude, Source::Http).await.unwrap();
        let raw: String = sqlx::query_scalar("SELECT body_json FROM hook_events WHERE provider='claude'").fetch_one(&p).await.unwrap();
        assert!(serde_json::from_str::<serde_json::Value>(&raw).unwrap()["payload"].get("prompt_id").is_none());
    }

    /// 兩則**不同**的事件不可以被去重併成一則。
    #[tokio::test]
    async fn two_different_events_are_both_stored() {
        let p = pool().await;
        accept(&p, &body("p1", "2026-09-17T12:00:00.000Z"), Source::Http).await.unwrap();
        accept(&p, &body("p2", "2026-09-17T12:00:00.000Z"), Source::Http).await.unwrap();
        accept(&p, &body("p1", "2026-09-17T12:00:01.000Z"), Source::Http).await.unwrap();
        let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM hook_events").fetch_one(&p).await.unwrap();
        assert_eq!(n, 3);
    }

    #[tokio::test]
    async fn same_second_post_tool_use_ids_do_not_collide_and_redeliveries_dedupe() {
        let p = pool().await;
        let at = "2026-09-27T12:30:00Z";
        let post_tool_use = |tool_use_id: &str| {
            body_with_payload(
                json!({
                    "hook_event_name": "PostToolUse",
                    "session_id": "s1",
                    "prompt_id": "turn-1",
                    "tool_use_id": tool_use_id,
                    "tool_name": "Bash"
                }),
                at,
            )
        };
        let first = post_tool_use("tool-use-1");
        let second = post_tool_use("tool-use-2");

        assert_eq!(accept(&p, &first, Source::Remote).await.unwrap(), Accepted::Stored);
        assert_eq!(accept(&p, &first, Source::Spool).await.unwrap(), Accepted::Duplicate, "同一事件重播");
        assert_eq!(accept(&p, &second, Source::Remote).await.unwrap(), Accepted::Stored, "同秒同回合的另一個 tool_use");
        assert_eq!(accept(&p, &second, Source::Spool).await.unwrap(), Accepted::Duplicate, "另一事件重播");

        let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM hook_events").fetch_one(&p).await.unwrap();
        assert_eq!(n, 2);
    }

    #[tokio::test]
    async fn same_second_post_tool_use_payloads_without_ids_are_distinguished() {
        let p = pool().await;
        let at = "2026-09-27T12:30:00Z";
        let post_tool_use = |command: &str| {
            body_with_payload(
                json!({
                    "hook_event_name": "PostToolUse",
                    "session_id": "s1",
                    "prompt_id": "turn-1",
                    "tool_name": "Bash",
                    "tool_input": {"command": command}
                }),
                at,
            )
        };
        let first = post_tool_use("herdr pane split");
        let second = post_tool_use("ls");

        assert_eq!(accept(&p, &first, Source::Remote).await.unwrap(), Accepted::Stored);
        assert_eq!(accept(&p, &first, Source::Spool).await.unwrap(), Accepted::Duplicate, "缺 ID 時原 body 重播仍去重");
        assert_eq!(accept(&p, &second, Source::Remote).await.unwrap(), Accepted::Stored, "不同 payload 不能被同秒合併");
        assert_eq!(accept(&p, &second, Source::Spool).await.unwrap(), Accepted::Duplicate);
    }

    #[tokio::test]
    async fn same_second_redelivery_matches_a_legacy_coarse_key_row() {
        let p = pool().await;
        let at = "2026-09-27T12:30:00Z";
        let post_tool_use = |tool_use_id: &str| {
            body_with_payload(
                json!({
                    "hook_event_name": "PostToolUse",
                    "session_id": "s1",
                    "prompt_id": "turn-1",
                    "tool_use_id": tool_use_id,
                    "tool_name": "Bash"
                }),
                at,
            )
        };
        let old_event = post_tool_use("legacy-tool-use");
        let old_key = legacy_dedupe_key(&old_event).unwrap();
        sqlx::query(
            "INSERT INTO hook_events (id, bot_id, provider, source, dedupe_key, body_json, received_at, attempts)
             VALUES ('legacy-event', ?, ?, 'remote', ?, ?, ?, 0)",
        )
        .bind(&old_event.bot_id)
        .bind(&old_event.provider)
        .bind(old_key)
        .bind(serde_json::to_string(&old_event).unwrap())
        .bind(at)
        .execute(&p)
        .await
        .unwrap();

        assert_eq!(accept(&p, &old_event, Source::Spool).await.unwrap(), Accepted::Duplicate, "升級前已收下的事件重播");
        assert_eq!(accept(&p, &post_tool_use("new-tool-use"), Source::Remote).await.unwrap(), Accepted::Stored);
        let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM hook_events").fetch_one(&p).await.unwrap();
        assert_eq!(n, 2, "舊 key 的事件與新同秒事件都保留，舊事件重播未新增");
    }

    #[tokio::test]
    async fn same_second_subagent_ids_do_not_collide_and_redeliveries_dedupe() {
        let p = pool().await;
        let at = "2026-09-27T12:30:00Z";

        for event in ["SubagentStart", "SubagentStop"] {
            let subagent = |agent_id: &str| {
                body_with_payload(
                    json!({
                        "hook_event_name": event,
                        "session_id": "s1",
                        "prompt_id": "turn-1",
                        "agent_id": agent_id,
                        "agent_type": "general-purpose"
                    }),
                    at,
                )
            };
            let first = subagent("agent-1");
            let second = subagent("agent-2");

            assert_eq!(accept(&p, &first, Source::Remote).await.unwrap(), Accepted::Stored, "{event}");
            assert_eq!(accept(&p, &first, Source::Spool).await.unwrap(), Accepted::Duplicate, "{event} 重播");
            assert_eq!(accept(&p, &second, Source::Remote).await.unwrap(), Accepted::Stored, "{event} 同秒的另一 agent");
            assert_eq!(accept(&p, &second, Source::Spool).await.unwrap(), Accepted::Duplicate, "{event} 另一事件重播");
        }

        let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM hook_events").fetch_one(&p).await.unwrap();
        assert_eq!(n, 4);
    }

    /// 認不出時間的 body 不參加去重：寧可多一列，也不要把兩則不同的事件併掉。
    #[tokio::test]
    async fn bodies_without_a_timestamp_are_never_deduped() {
        let p = pool().await;
        let mut b = body("p1", "x");
        b.received_at = None;
        assert!(dedupe_key(&b).is_none());
        accept(&p, &b, Source::Http).await.unwrap();
        accept(&p, &b, Source::Http).await.unwrap();
        let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM hook_events").fetch_one(&p).await.unwrap();
        assert_eq!(n, 2);
    }

    /// 失敗的列留在收件匣裡等下一輪，不會被標成處理完——「暫時失敗不等於事件消失」。
    #[tokio::test]
    async fn a_failed_event_stays_pending_and_backs_off() {
        let p = pool().await;
        accept(&p, &body("p1", "2026-09-17T12:00:00.000Z"), Source::Http).await.unwrap();
        let row = pending(&p, &db::now(), 10).await.unwrap().pop().unwrap();
        mark_failed(&p, &row.id, 1, "boom").await.unwrap();

        assert!(pending(&p, &db::now(), 10).await.unwrap().is_empty(), "退避中");
        let (processed, attempts, err): (Option<String>, i64, Option<String>) =
            sqlx::query_as("SELECT processed_at, attempts, last_error FROM hook_events WHERE id = ?")
                .bind(&row.id)
                .fetch_one(&p)
                .await
                .unwrap();
        assert!(processed.is_none(), "沒有被當成處理完");
        assert_eq!(attempts, 1);
        assert_eq!(err.as_deref(), Some("boom"));
        let later = "2099-01-01T00:00:00.000Z";
        assert_eq!(pending(&p, later, 10).await.unwrap().len(), 1, "退避過了要再試");
    }

    /// #911：一顆 bot 的列失敗退避中，它後面的列不插隊（順序不翻）；別顆 bot 的列照常出列。退避到了兩列依序一起回來。
    #[tokio::test]
    async fn a_failed_row_blocks_later_rows_of_the_same_bot_only() {
        let p = pool().await;
        let mut other = body("o1", "2026-09-17T12:00:02.000Z");
        other.bot_id = "b2".into();
        accept(&p, &body("a1", "2026-09-17T12:00:00.000Z"), Source::Http).await.unwrap();
        accept(&p, &body("a2", "2026-09-17T12:00:01.000Z"), Source::Http).await.unwrap();
        accept(&p, &other, Source::Http).await.unwrap();
        let first = pending(&p, &db::now(), 10).await.unwrap();
        assert_eq!(first.len(), 3, "全部都到期");
        assert_eq!(first.iter().map(|r| r.bot_id.as_str()).collect::<Vec<_>>(), vec!["b1", "b1", "b2"]);

        mark_failed(&p, &first[0].id, 1, "boom").await.unwrap();
        let now = pending(&p, &db::now(), 10).await.unwrap();
        assert_eq!(now.iter().map(|r| r.bot_id.as_str()).collect::<Vec<_>>(), vec!["b2"], "b1 的 a1 退避中：a2 不插隊，b2 照常");

        let later = pending(&p, "2099-01-01T00:00:00.000Z", 10).await.unwrap();
        assert_eq!(later.len(), 3, "退避過了：三列都回來");
        assert_eq!(later[0].id, first[0].id, "a1 仍在 a2 前面");
        assert_eq!(later[1].id, first[1].id);
    }

    #[tokio::test]
    async fn last_error_does_not_echo_an_invalid_hook_body() {
        let p = pool().await;
        let b = body("bad", "2026-09-17T12:00:00.000Z");
        accept(&p, &b, Source::Http).await.unwrap();
        let id: String = sqlx::query_scalar("SELECT id FROM hook_events LIMIT 1").fetch_one(&p).await.unwrap();
        let secret = "PRIVATE-HOOK-PROMPT-398";
        let invalid_body = serde_json::to_string(secret).unwrap();
        sqlx::query("UPDATE hook_events SET body_json = ? WHERE id = ?").bind(&invalid_body).bind(&id).execute(&p).await.unwrap();
        let stored_body: String = sqlx::query_scalar("SELECT body_json FROM hook_events WHERE id = ?").bind(&id).fetch_one(&p).await.unwrap();
        let error = serde_json::from_str::<HookBody>(&stored_body).unwrap_err();
        assert!(error.to_string().contains(secret), "the invalid type error demonstrates the payload echo");
        mark_dead(&p, &id, unparseable_body_reason()).await.unwrap();
        let last_error: String = sqlx::query_scalar("SELECT last_error FROM hook_events WHERE id = ?").bind(&id).fetch_one(&p).await.unwrap();
        assert!(!last_error.contains(secret), "stored last_error exposed invalid body contents: {last_error}");
    }

    /// #1066：排除忙碌的 bot 後，它的積壓不佔這一批；被排除的列沒有被標記，之後照常出列。
    #[tokio::test]
    async fn excluded_bots_do_not_fill_the_batch_and_keep_their_rows() {
        let p = pool().await;
        for i in 0..3 {
            accept(&p, &body(&format!("a{i}"), "2026-09-17T12:00:00.000Z"), Source::Http).await.unwrap();
        }
        let mut other = body("o1", "2026-09-17T12:00:03.000Z");
        other.bot_id = "b2".into();
        accept(&p, &other, Source::Http).await.unwrap();

        let rows = pending_excluding(&p, &db::now(), 2, &["b1".to_string()], &[]).await.unwrap();
        assert_eq!(rows.iter().map(|r| r.bot_id.as_str()).collect::<Vec<_>>(), vec!["b2"], "b1 的三列不佔這一批，b2 撈得到");
        assert_eq!(pending(&p, &db::now(), 10).await.unwrap().len(), 4, "被排除的列沒有被標記，之後照常出列");
    }

    /// #1626：已經交給撞題 lane 的列（`exclude_events`）不佔這一批，後面的列照常撈得到。
    #[tokio::test]
    async fn excluded_events_do_not_fill_the_batch_and_keep_their_rows() {
        let p = pool().await;
        for i in 0..3 {
            accept(&p, &body(&format!("a{i}"), "2026-09-17T12:00:00.000Z"), Source::Http).await.unwrap();
        }
        let mut other = body("o1", "2026-09-17T12:00:03.000Z");
        other.bot_id = "b2".into();
        accept(&p, &other, Source::Http).await.unwrap();

        let in_flight: Vec<String> = sqlx::query_scalar("SELECT id FROM hook_events ORDER BY rowid LIMIT 2").fetch_all(&p).await.unwrap();
        let rows = pending_excluding(&p, &db::now(), 2, &[], &in_flight).await.unwrap();
        assert_eq!(rows.len(), 2, "在途的兩列不佔這一批，後面的列撈得到");
        assert!(rows.iter().all(|r| !in_flight.contains(&r.id)), "在途的列不再被撈出來");
        assert_eq!(pending(&p, &db::now(), 10).await.unwrap().len(), 4, "在途的列沒有被標記，之後照常出列");
    }

    #[test]
    fn retry_delay_uses_the_one_based_failure_count() {
        assert_eq!(backoff(1), Duration::from_secs(1), "第一次失敗後等 1 秒");
        assert_eq!(backoff(2), Duration::from_secs(2));
        assert_eq!(backoff(99), Duration::from_secs(256));
    }

    /// 收件匣照**寫入順序**出列（`rowid`），不看 ULID。
    #[tokio::test]
    async fn events_come_out_in_write_order() {
        let p = pool().await;
        for i in 0..3 {
            accept(&p, &body(&format!("p{i}"), "2026-09-17T12:00:00.000Z"), Source::Http).await.unwrap();
        }
        let ids: Vec<String> = pending(&p, &db::now(), 10)
            .await
            .unwrap()
            .iter()
            .map(|r| serde_json::from_str::<HookBody>(&r.body_json).unwrap().payload["prompt_id"].as_str().unwrap().to_string())
            .collect();
        assert_eq!(ids, vec!["p0", "p1", "p2"]);
    }

    #[tokio::test]
    async fn processed_rows_are_pruned_but_pending_ones_are_kept() {
        let p = pool().await;
        accept(&p, &body("old", "2026-09-17T12:00:00.000Z"), Source::Http).await.unwrap();
        accept(&p, &body("new", "2026-09-17T12:00:01.000Z"), Source::Http).await.unwrap();
        sqlx::query("UPDATE hook_events SET processed_at = '2000-01-01T00:00:00.000Z' WHERE dedupe_key LIKE '%|old'")
            .execute(&p)
            .await
            .unwrap();
        prune(&p).await.unwrap();
        let left: Vec<String> = sqlx::query_scalar("SELECT dedupe_key FROM hook_events").fetch_all(&p).await.unwrap();
        assert_eq!(left.len(), 1, "只剩還沒處理的那列");
        assert!(left[0].ends_with("|new"));
    }

    #[test]
    fn the_backoff_grows_and_is_capped() {
        assert_eq!(backoff(0), Duration::from_secs(1));
        assert_eq!(backoff(1), Duration::from_secs(1));
        assert_eq!(backoff(2), Duration::from_secs(2));
        assert_eq!(backoff(3), Duration::from_secs(4));
        assert_eq!(backoff(99), Duration::from_secs(256), "8 次之後就到頂");
    }

    #[tokio::test]
    async fn codex_same_turn_notify_and_stop_share_key_and_dedupe() {
        let p = pool().await;
        let session = "s-codex-1";
        let turn = "turn-42";

        let legacy_notify = HookBody {
            bot_id: "b1".into(),
            provider: "codex".into(),
            payload: json!({
                "type": "agent-turn-complete",
                "thread-id": session,
                "turn-id": turn,
                "last-assistant-message": "Done via notify"
            }),
            received_at: Some("2026-10-25T12:00:00.000Z".into()),
            truncated: false,
            run_id: None,
        };

        let new_stop = HookBody {
            bot_id: "b1".into(),
            provider: "codex".into(),
            payload: json!({
                "hook_event_name": "Stop",
                "session_id": session,
                "turn_id": turn,
                "last_assistant_message": "Done via stop",
                "stop_hook_active": false
            }),
            received_at: Some("2026-10-25T12:00:01.500Z".into()),
            truncated: false,
            run_id: None,
        };

        let key1 = dedupe_key(&legacy_notify);
        let key2 = dedupe_key(&new_stop);
        assert!(key1.is_some());
        assert_eq!(key1, key2, "notify 與 Stop 應產生相同 canonical dedupe_key");
        assert_eq!(key1.unwrap(), format!("codex|completed|{}:{session}:{}:{turn}", session.len(), turn.len()));

        assert_eq!(accept(&p, &legacy_notify, Source::Http).await.unwrap(), Accepted::Stored);
        assert_eq!(accept(&p, &new_stop, Source::Http).await.unwrap(), Accepted::Duplicate, "同 turn 的 Stop 應被去重");

        let next_turn_stop = HookBody {
            bot_id: "b1".into(),
            provider: "codex".into(),
            payload: json!({
                "hook_event_name": "Stop",
                "session_id": session,
                "turn_id": "turn-43",
                "last_assistant_message": "Next turn",
                "stop_hook_active": false
            }),
            received_at: Some("2026-10-25T12:00:02.000Z".into()),
            truncated: false,
            run_id: None,
        };
        assert_eq!(accept(&p, &next_turn_stop, Source::Http).await.unwrap(), Accepted::Stored, "不同 turn 應獨立收下");

        let p2 = pool().await;
        assert_eq!(accept(&p2, &new_stop, Source::Http).await.unwrap(), Accepted::Stored);
        assert_eq!(accept(&p2, &legacy_notify, Source::Http).await.unwrap(), Accepted::Duplicate, "notify 後到應被去重");

        let active_stop = HookBody {
            bot_id: "b1".into(),
            provider: "codex".into(),
            payload: json!({
                "hook_event_name": "Stop",
                "session_id": session,
                "turn_id": "turn-44",
                "stop_hook_active": true
            }),
            received_at: Some("2026-10-25T12:00:03.000Z".into()),
            truncated: false,
            run_id: None,
        };
        let active_key = dedupe_key(&active_stop).unwrap();
        assert_ne!(active_key, format!("codex|completed|{}:{session}:7:turn-44", session.len()), "active stop 不應使用 canonical completed key");

        let missing_turn = HookBody {
            bot_id: "b1".into(),
            provider: "codex".into(),
            payload: json!({
                "hook_event_name": "Stop",
                "session_id": session,
            }),
            received_at: Some("2026-10-25T12:00:04.000Z".into()),
            truncated: false,
            run_id: None,
        };
        let legacy_key = dedupe_key(&missing_turn).unwrap();
        assert!(legacy_key.starts_with("codex|2026-10-25T12:00:04.000Z|Stop|"), "缺 turn_id 應維持 legacy dedupe key");
    }

    #[tokio::test]
    async fn codex_canonical_key_does_not_collide_with_delimiter_in_ids() {
        let p = pool().await;
        let b1 = HookBody {
            bot_id: "b1".into(),
            provider: "codex".into(),
            payload: json!({
                "hook_event_name": "Stop",
                "session_id": "sess|a",
                "turn_id": "b|c",
                "stop_hook_active": false
            }),
            received_at: Some("2026-10-25T12:00:00.000Z".into()),
            truncated: false,
            run_id: None,
        };

        let b2 = HookBody {
            bot_id: "b1".into(),
            provider: "codex".into(),
            payload: json!({
                "hook_event_name": "Stop",
                "session_id": "sess",
                "turn_id": "a|b|c",
                "stop_hook_active": false
            }),
            received_at: Some("2026-10-25T12:00:00.000Z".into()),
            truncated: false,
            run_id: None,
        };

        let key1 = dedupe_key(&b1).unwrap();
        let key2 = dedupe_key(&b2).unwrap();
        assert_ne!(key1, key2, "含 '|' 分隔符的 native ID 絕不能碰撞");

        assert_eq!(accept(&p, &b1, Source::Http).await.unwrap(), Accepted::Stored);
        assert_eq!(accept(&p, &b2, Source::Http).await.unwrap(), Accepted::Stored);
    }
}
