//! agy 還沒完全閒置的證據（#2146 ＋ statusLine 即時狀態）。
//!
//! 來源有二：
//! 1. **Stop hook 的 `fullyIdle:false`**：背景工作還在跑時 agy 先送一則 `fullyIdle:false` 的 Stop，herdr 這時照樣報 idle，
//!    5 秒終端備援與 5 分鐘閒置收尾都會把還在工作的回合誤收。這裡記「這個 run 的這一個 turn 還有背景工作」，綁 exact run_id＋turn_id，
//!    別的 turn 不受影響。statusLine 報過 `task_count > 0` 也記同一筆。
//! 2. **statusLine 的 `agent_state` ＋ `task_count`（＋ `tool_confirmation_pending`）**：agy 每當狀態改變就把整包 JSON 給
//!    `agy-hook.sh state`。最新一筆顯示 `task_count > 0`、`tool_confirmation_pending == true` 或 `agent_state` 是工作中狀態
//!    （`working`／`tool_use`／`reviewing`／`initializing`／`authenticating`）就不收。statusLine 沒來（舊版、沒有 hook 的子 agent）時
//!    維持 Stop 證據＋畫面判讀備援。
//!
//! **只有較新的正向證據能解除**（#2266）：同 turn 的 `fullyIdle:true` Stop，或比證據新的 statusLine 說 idle＋零工作＋無待確認。
//! 等多久都不解除；回報多久以前只影響顯示。
//!
//! **重啟**：背景工作的證據存在 `turns.agy_not_idle_at`，statusLine 存在 `runs.status_json`（回報時間是 `agm_state_at`），
//! 由 [`restore`] 接回來。進行中的回合才接：回合已經結束的舊狀態不該擋住佇列。

use serde_json::Value;
use std::collections::HashMap;
use std::sync::{Mutex, OnceLock};

/// `runs.status_json` 裡記 statusLine 回報時間的欄位（RFC 3339）。
pub const REPORTED_AT_KEY: &str = "agm_state_at";

/// `hookrecv::classify` 對 `fullyIdle:false` 的 Ignore 理由；process 靠它辨認並記證據。
pub const NOT_IDLE_REASON: &str = "agy stop with background work still running";

struct Evidence {
    turn_id: String,
    /// agy 那台報的時間（unix 毫秒），跟 statusLine 的回報時間同一台鐘。
    at: i64,
}

/// statusLine 最新回報的即時狀態（per run）。
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct LiveState {
    pub agent_state: Option<String>,
    pub task_count: u32,
    pub pending_input_count: u32,
    pub tool_confirmation_pending: bool,
    /// agy 回報這一筆的時間（unix 毫秒）；`0`＝不知道（升級前存的）。
    pub reported_at: i64,
    /// 這一筆之後 daemon 又插了一句話進去（[`note_inserted`]）：idle 已經不算數，等下一筆 statusLine。
    pub inserted_at: i64,
}

fn now_ms() -> i64 {
    chrono::Utc::now().timestamp_millis()
}

impl LiveState {
    /// `runs.status_json` 裡 statusLine 寫的那一份；不是 statusLine 寫的回 `None`。
    pub fn from_status_json(raw: Option<&str>) -> Option<Self> {
        let v: Value = serde_json::from_str(raw?).ok()?;
        let state = v.get("agent_state").and_then(Value::as_str).map(str::trim).filter(|s| !s.is_empty())?;
        let count = |key: &str| v.get(key).and_then(Value::as_u64).unwrap_or(0) as u32;
        Some(Self {
            agent_state: Some(state.to_ascii_lowercase()),
            task_count: count("task_count"),
            pending_input_count: count("pending_input_count"),
            tool_confirmation_pending: v.get("tool_confirmation_pending").and_then(Value::as_bool).unwrap_or(false),
            reported_at: v
                .get(REPORTED_AT_KEY)
                .and_then(Value::as_str)
                .and_then(|t| chrono::DateTime::parse_from_rfc3339(t).ok())
                .map_or(0, |t| t.timestamp_millis()),
            inserted_at: 0,
        })
    }

    /// 主對話停在輸入框：閒置、沒有待確認的工具、沒有還沒處理的輸入，而且是上一次插話之後才報的。
    pub fn is_waiting_for_input(&self) -> bool {
        self.agent_state.as_deref() == Some("idle")
            && !self.tool_confirmation_pending
            && self.pending_input_count == 0
            && (self.inserted_at == 0 || self.reported_at > self.inserted_at)
    }

    /// statusLine 自己說現在是不是還在忙（前景工作、背景 task 或待確認）。
    pub fn is_busy(&self) -> bool {
        if self.task_count > 0 || self.tool_confirmation_pending {
            return true;
        }
        matches!(
            self.agent_state.as_deref(),
            Some("working" | "tool_use" | "reviewing" | "initializing" | "authenticating")
        )
    }

    /// statusLine 明確證明目前已完全閒置（`agent_state == "idle"` 且無背景工作、無待確認）。
    pub fn is_fully_idle(&self) -> bool {
        self.agent_state.as_deref() == Some("idle") && self.task_count == 0 && !self.tool_confirmation_pending
    }
}

fn store() -> &'static Mutex<HashMap<String, Evidence>> {
    static S: OnceLock<Mutex<HashMap<String, Evidence>>> = OnceLock::new();
    S.get_or_init(Default::default)
}

fn live_store() -> &'static Mutex<HashMap<String, LiveState>> {
    static L: OnceLock<Mutex<HashMap<String, LiveState>>> = OnceLock::new();
    L.get_or_init(Default::default)
}

fn lock() -> std::sync::MutexGuard<'static, HashMap<String, Evidence>> {
    store().lock().unwrap_or_else(|e| e.into_inner())
}

fn live_lock() -> std::sync::MutexGuard<'static, HashMap<String, LiveState>> {
    live_store().lock().unwrap_or_else(|e| e.into_inner())
}

/// 這個 run 的這個 turn 在 `at` 這一刻還有背景工作。手上的 statusLine 已經比它新而且完全閒置就不記，回 `false`。
fn note_evidence(run_id: &str, turn_id: &str, at: i64) -> bool {
    if live_lock().get(run_id).is_some_and(|s| s.is_fully_idle() && s.reported_at > at) {
        return false;
    }
    let mut m = lock();
    let at = m.get(run_id).filter(|e| e.turn_id == turn_id).map_or(at, |e| e.at.max(at));
    m.insert(run_id.to_string(), Evidence { turn_id: turn_id.to_string(), at });
    true
}

pub fn mark_not_idle(run_id: &str, turn_id: &str) {
    note_evidence(run_id, turn_id, now_ms());
}

/// 這則 `fullyIdle:true` 的 Stop 比同一個在途回合的背景工作證據還早：早的不是結束，不收回合也不清證據。沒有時間照現況（`false`）。
pub async fn stop_predates_evidence(db: &sqlx::SqlitePool, run: &am_base::db::Run, received_at: Option<&str>) -> anyhow::Result<bool> {
    let Some(fired) = received_at.and_then(|t| chrono::DateTime::parse_from_rfc3339(t).ok()) else { return Ok(false) };
    restore(db, run).await?;
    let Some(turn) = am_base::db::in_flight_turn(db, &run.id).await? else { return Ok(false) };
    Ok(lock().get(&run.id).is_some_and(|e| e.turn_id == turn.id && fired.timestamp_millis() < e.at))
}

/// 收到 `fullyIdle:false`（或 statusLine 說還有背景工作）：這個 run 的這個 turn 還沒完全閒置，重啟後也算。
pub async fn record_not_idle(db: &sqlx::SqlitePool, run: &am_base::db::Run, turn_id: &str, at: Option<chrono::DateTime<chrono::Utc>>) -> sqlx::Result<()> {
    restore(db, run).await?;
    let at = at.map_or_else(now_ms, |t| t.timestamp_millis().min(now_ms()));
    if note_evidence(&run.id, turn_id, at) {
        sqlx::query("UPDATE turns SET agy_not_idle_at = MAX(COALESCE(agy_not_idle_at, 0), ?) WHERE id = ?").bind(at).bind(turn_id).execute(db).await?;
    }
    Ok(())
}

async fn forget_stored_evidence(db: &sqlx::SqlitePool, run_id: &str) -> sqlx::Result<()> {
    sqlx::query("UPDATE turns SET agy_not_idle_at = NULL WHERE run_id = ? AND agy_not_idle_at IS NOT NULL").bind(run_id).execute(db).await.map(|_| ())
}

/// 同 run 的 `fullyIdle:true` Stop（或回合已收）：同時解除 Stop 的 `fullyIdle:false` 與過時的 statusLine 忙碌狀態，
/// 避免遠端 spool 未在 TurnComplete 後補送 `idle` statusLine 時讓排隊通知（如 child 完成回報）永久卡死。
///
/// 留一筆空的而不是拿掉：拿掉的話 [`restore`] 會把 DB 裡那份過時的忙碌狀態接回來。
pub fn clear(run_id: &str) {
    lock().remove(run_id);
    live_lock().insert(run_id.to_string(), LiveState { reported_at: now_ms(), ..Default::default() });
}

/// [`clear`] 之外把存著的兩份也清掉：只清記憶體的話，daemon 重啟後 [`restore`] 會把回合結束前的背景工作接回來。
/// 回報時間不動，之後的 statusLine 照樣比得出先後。
pub async fn clear_stored(db: &sqlx::SqlitePool, run_id: &str) -> sqlx::Result<()> {
    clear(run_id);
    forget_stored_evidence(db, run_id).await?;
    sqlx::query(
        "UPDATE runs SET status_json = json_set(status_json, '$.agent_state', 'idle', '$.task_count', 0, '$.pending_input_count', 0,
                                                '$.tool_confirmation_pending', json('false'))
          WHERE id = ? AND CASE WHEN json_valid(status_json) THEN json_extract(status_json, '$.agent_state') END IS NOT NULL",
    )
    .bind(run_id)
    .execute(db)
    .await?;
    Ok(())
}

/// 回合收成 failed（Esc 中斷、API／額度失敗）之後呼叫：這一回合留下的忙碌證據跟著清，只清這個 run。
/// 呼叫端只在 `fail_on` 真的收掉 in-flight、交易已提交之後呼叫；只有 agy 的 run 會動。
pub async fn clear_for_failed_turn(db: &sqlx::SqlitePool, turn_id: &str) -> sqlx::Result<()> {
    let Some((run_id,)) = sqlx::query_as::<_, (String,)>(
        "SELECT r.id FROM turns t JOIN runs r ON r.id = t.run_id JOIN bots b ON b.id = r.bot_id
          WHERE t.id = ? AND t.status = 'failed' AND b.kind = 'agy'",
    )
    .bind(turn_id)
    .fetch_optional(db)
    .await?
    else {
        return Ok(());
    };
    clear_stored(db, &run_id).await
}

/// daemon 重啟後記憶體是空的：這個 run 第一次用到時，把進行中那一回合的背景工作證據、最後一筆 statusLine 與最後一次插話的時間接回來。
/// 沒有進行中的回合就記一筆空的：存著的是已經結束那一回合的狀態。
pub async fn restore(db: &sqlx::SqlitePool, run: &am_base::db::Run) -> sqlx::Result<()> {
    if live_lock().contains_key(&run.id) {
        return Ok(());
    }
    let turn: Option<(String, Option<i64>)> =
        sqlx::query_as("SELECT id, agy_not_idle_at FROM turns WHERE run_id = ? AND status = 'in_flight' ORDER BY created_at DESC, rowid DESC LIMIT 1").bind(&run.id).fetch_optional(db).await?;
    let mut state = LiveState::default();
    if let Some((turn_id, not_idle_at)) = turn {
        state = LiveState::from_status_json(run.status_json.as_deref()).unwrap_or_default();
        let inserted: Option<String> = sqlx::query_scalar(
            "SELECT MAX(at) FROM (SELECT created_at AS at FROM codex_steers WHERE bot_id = ? AND turn_id = ?
                                  UNION ALL SELECT created_at FROM messages WHERE turn_id = ? AND sent_via = 'supplement')",
        )
        .bind(&run.bot_id)
        .bind(&turn_id)
        .bind(&turn_id)
        .fetch_one(db)
        .await?;
        state.inserted_at = inserted.and_then(|t| chrono::DateTime::parse_from_rfc3339(&t).ok()).map_or(0, |t| t.timestamp_millis());
        if let Some(at) = stored_evidence(&state, not_idle_at) {
            lock().entry(run.id.clone()).or_insert(Evidence { turn_id, at });
        }
    }
    live_lock().entry(run.id.clone()).or_insert(state);
    Ok(())
}

/// 把回報時間記進要存的 `status_json`。狀態沒變就沿用上次的時間（三十秒內、中間沒有插話），不為了時間欄位每筆都重寫。
/// `refresh_idle`（agy 且有在途回合）：同內容但較新的閒置零工作回報要把新時間寫進去，否則重啟後較舊的 false 會被當成較新。
pub fn stamp_reported_at(run_id: &str, rich: &str, prev: Option<&str>, reported_at: Option<chrono::DateTime<chrono::Utc>>, refresh_idle: bool) -> String {
    let Ok(mut v) = serde_json::from_str::<Value>(rich) else { return rich.to_string() };
    let at = reported_at.map_or_else(now_ms, |t| t.timestamp_millis().min(now_ms()));
    let (old, new) = (LiveState::from_status_json(prev), LiveState::from_status_json(Some(rich)));
    let inserted_at = live_state(run_id).map_or(0, |s| s.inserted_at);
    let refresh = refresh_idle && new.as_ref().is_some_and(LiveState::is_fully_idle);
    let keep = old.filter(|o| o.reported_at > inserted_at).filter(|o| {
        !refresh && new.as_ref().is_some_and(|n| LiveState { reported_at: o.reported_at, ..n.clone() } == *o) && (0..30_000).contains(&(at - o.reported_at))
    });
    let at = keep.map_or(at, |o| o.reported_at);
    let stamp = chrono::DateTime::from_timestamp_millis(at).map(|t| t.to_rfc3339_opts(chrono::SecondsFormat::Millis, true));
    if let (Some(o), Some(stamp)) = (v.as_object_mut(), stamp) {
        o.insert(REPORTED_AT_KEY.into(), Value::String(stamp));
    }
    v.to_string()
}

/// daemon 剛把使用者的一句話插進這個 run：手上那筆 idle 是插話之前的，等下一筆 statusLine 才准再插。
pub(super) fn note_inserted(run_id: &str) {
    if let Some(state) = live_lock().get_mut(run_id) {
        state.inserted_at = now_ms();
    }
}

/// 回合還在等背景工作、主對話閒置（#2266）：statusLine 說 idle、沒有待確認，而且還有背景工作（計數或這個 turn 的 `fullyIdle:false`）。
pub(super) fn waiting_on_background(run_id: &str, turn_id: &str) -> Option<LiveState> {
    let state = live_state(run_id)?;
    (state.is_waiting_for_input() && (state.task_count > 0 || lock().get(run_id).is_some_and(|e| e.turn_id == turn_id))).then_some(state)
}

/// 收到 agy `statusLine`（`state`）：更新這個 run 的即時狀態。比背景工作的證據新、而且完全閒置（idle＋零工作＋無待確認）就解除證據，
/// 避免背景工作結束後沒有第二則 Stop 時一直卡住。
pub fn note_statusline(
    run_id: &str,
    agent_state: Option<&str>,
    task_count: u32,
    pending_input_count: u32,
    tool_confirmation_pending: bool,
) {
    note_statusline_at(run_id, agent_state, task_count, pending_input_count, tool_confirmation_pending, None);
}

/// 同 [`note_statusline`]，`reported_at` 是 agy 那台報的時間（遠端 spool 晚到時不是現在）。比手上那筆舊的不收，回 `false`。
pub fn note_statusline_at(
    run_id: &str,
    agent_state: Option<&str>,
    task_count: u32,
    pending_input_count: u32,
    tool_confirmation_pending: bool,
    reported_at: Option<chrono::DateTime<chrono::Utc>>,
) -> bool {
    let now = now_ms();
    let mut state = LiveState {
        agent_state: agent_state.map(str::trim).filter(|s| !s.is_empty()).map(str::to_ascii_lowercase),
        task_count,
        pending_input_count,
        tool_confirmation_pending,
        reported_at: reported_at.map_or(now, |t| t.timestamp_millis().min(now)),
        inserted_at: 0,
    };
    let released_at = state.is_fully_idle().then_some(state.reported_at);
    {
        let mut live = live_lock();
        if reported_at.is_some() && live.get(run_id).is_some_and(|prev| prev.agent_state.is_some() && prev.reported_at > state.reported_at) {
            return false;
        }
        state.inserted_at = live.get(run_id).map_or(0, |prev| prev.inserted_at);
        live.insert(run_id.to_string(), state);
    }
    if let Some(released_at) = released_at {
        let mut m = lock();
        if m.get(run_id).is_some_and(|e| released_at > e.at) {
            m.remove(run_id);
        }
    }
    true
}

/// [`note_statusline_at`] 加上存檔：重啟後要記得的證據跟著記上或拿掉。`false`＝比手上那筆舊，沒有收。
pub async fn apply_statusline(
    db: &sqlx::SqlitePool,
    run: &am_base::db::Run,
    agent_state: Option<&str>,
    task_count: u32,
    pending_input_count: u32,
    tool_confirmation_pending: bool,
    reported_at: Option<chrono::DateTime<chrono::Utc>>,
) -> anyhow::Result<bool> {
    restore(db, run).await?;
    let had = lock().contains_key(&run.id);
    if !note_statusline_at(&run.id, agent_state, task_count, pending_input_count, tool_confirmation_pending, reported_at) {
        return Ok(false);
    }
    let has = lock().contains_key(&run.id);
    if had && !has {
        forget_stored_evidence(db, &run.id).await?;
    }
    if task_count > 0 {
        if let Some(turn) = am_base::db::in_flight_turn(db, &run.id).await? {
            if !lock().get(&run.id).is_some_and(|e| e.turn_id == turn.id) {
                record_not_idle(db, run, &turn.id, reported_at).await?;
            }
        }
    }
    Ok(true)
}

/// 讀取這個 run 最近一次 statusLine 記下的狀態（沒有收過 statusLine 回 `None`）。
pub fn live_state(run_id: &str) -> Option<LiveState> {
    live_lock().get(run_id).cloned()
}

/// 這個 run 的 statusLine 是否回報正在等待工具權限確認（`tool_confirmation_pending == true`）。
pub fn tool_confirmation_pending(run_id: &str) -> bool {
    live_lock().get(run_id).is_some_and(|s| s.tool_confirmation_pending)
}

/// 這個 turn 還有未解除的背景工作證據或 statusLine 忙碌證據嗎。
pub fn holds(run_id: &str, turn_id: &str) -> bool {
    live_lock().get(run_id).is_some_and(LiveState::is_busy) || lock().get(run_id).is_some_and(|e| e.turn_id == turn_id)
}

/// [`holds`]，但重啟後記憶體還沒由 [`restore`] 接回來時，改看資料庫存的進行中回合證據。只讀資料庫，不接回記憶體。
/// 記憶體已經有這個 run 的狀態就以記憶體為準（與 [`restore`] 相同）。
pub async fn is_held_stored(db: &sqlx::SqlitePool, run: &am_base::db::Run, turn_id: &str) -> sqlx::Result<bool> {
    if holds(&run.id, turn_id) {
        return Ok(true);
    }
    if live_lock().contains_key(&run.id) {
        return Ok(false);
    }
    let stored: Option<(Option<i64>,)> =
        sqlx::query_as("SELECT agy_not_idle_at FROM turns WHERE id = ? AND run_id = ? AND status = 'in_flight'").bind(turn_id).bind(&run.id).fetch_optional(db).await?;
    let Some((not_idle_at,)) = stored else { return Ok(false) };
    let state = LiveState::from_status_json(run.status_json.as_deref()).unwrap_or_default();
    Ok(state.is_busy() || stored_evidence(&state, not_idle_at).is_some())
}

/// 重啟後持久的 `agy_not_idle_at` 還算不算證據：比它新的閒置 statusLine 會推翻它。[`restore`] 與 [`is_held_stored`] 共用這一份判斷。
fn stored_evidence(state: &LiveState, not_idle_at: Option<i64>) -> Option<i64> {
    not_idle_at.filter(|at| !(state.is_fully_idle() && state.reported_at > *at))
}

/// 終端收尾（備援、閒置收尾）該不該放手：statusLine 顯示還在忙、背景工作的證據未解除，或畫面結構上還在忙。存著的證據讀不到也不收。
/// 畫面底部的 `N task(s) · /tasks` 也擋（#2266）：daemon 重啟後 statusLine 可能一筆都還沒來。
pub async fn should_hold(db: &sqlx::SqlitePool, run: &am_base::db::Run, turn_id: &str, screen: &str) -> bool {
    if let Err(error) = restore(db, run).await {
        tracing::warn!(run = %run.id, %error, "agy busy evidence unreadable; leaving the turn in flight");
        return true;
    }
    holds(&run.id, turn_id) || am_base::agy_screen::is_busy(screen) || tasks_on_screen(screen) > 0
}

/// 畫面底部標的背景工作數；`screen` 可以帶 ANSI（[`super::delivery::read_composer`] 讀回來的就是）。
fn tasks_on_screen(screen: &str) -> u32 {
    crate::background_jobs::parse("agy", &screen.lines().map(am_base::composer_parse::strip_ansi).collect::<Vec<_>>().join("\n"))
}

pub fn retain_runs(active: &[String]) {
    super::agy_insert::retain_runs(active);
    lock().retain(|id, _| active.contains(id));
    live_lock().retain(|id, _| active.contains(id));
}

/// 測試用：模擬 daemon 重啟，這個 run 的記憶體證據全部不見。
#[cfg(feature = "test-hooks")]
pub fn forget_for_test(run_id: &str) {
    lock().remove(run_id);
    live_lock().remove(run_id);
}
