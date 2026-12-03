//! agy 還沒完全閒置的證據（#2146 ＋ statusLine 即時狀態）。
//!
//! 來源有二：
//! 1. **Stop hook 的 `fullyIdle:false`**：背景工作還在跑時 agy 先送一則 `fullyIdle:false` 的 Stop，herdr 這時照樣報 idle，
//!    5 秒終端備援與 5 分鐘閒置收尾都會把還在工作的回合誤收。這裡記「這個 run 的這一個 turn 收過 `fullyIdle:false`」，
//!    綁 exact run_id＋turn_id：別的 turn 不受影響；之後同 turn 的 `fullyIdle:true` Stop、或 agy 又動過（working）再回 idle、
//!    或 statusLine 明確回報 `agent_state == "idle"` 且 `task_count == 0`，才解除。
//! 2. **statusLine 的 `agent_state` ＋ `task_count`（＋ `tool_confirmation_pending`）**：agy 每當狀態改變就把整包 JSON 給
//!    `agy-hook.sh state`。只要最新一筆 statusLine 顯示 `task_count > 0`（背景工作還在跑）、`tool_confirmation_pending == true`
//!    （工具待確認）、或 `agent_state` 是工作中狀態（`working`／`tool_use`／`reviewing`／`initializing`／`authenticating`），
//!    終端備援與閒置收尾就不收回合；當背景工作結束、statusLine 回到 `agent_state == "idle"` 且 `task_count == 0` 時放行，
//!    既不會一直卡在「輸出中」也不會提早誤收。statusLine 沒來（舊版、沒有 hook 的子 agent）時維持 Stop 證據＋畫面判讀備援。

//!
//! **時效與重啟（#2266）**：statusLine 只在狀態改變時才來，所以每一筆都記 agy 那台報的時間，也存進 `runs.status_json` 的
//! `agm_state_at`；daemon 重啟後由 [`hydrate`] 從那裡接回來。證據太久沒更新不等於背景做完了：只有 [`super::agy_wait::release_if_stale`]
//! 在畫面與 transcript 都停著時才作廢（[`clear_stored`]）。

use serde_json::Value;
use std::collections::HashMap;
use std::sync::{Mutex, OnceLock};

/// `runs.status_json` 裡記 statusLine 回報時間的欄位（RFC 3339）。
pub const REPORTED_AT_KEY: &str = "agm_state_at";

/// statusLine 超過這麼久沒更新就不能單獨當證據（#2266）：agy 一個前景步驟很少十分鐘沒有任何狀態變化。
pub const STALE_AFTER_SECS: i64 = 600;

/// `hookrecv::classify` 對 `fullyIdle:false` 的 Ignore 理由；process 靠它辨認並記證據。
pub const NOT_IDLE_REASON: &str = "agy stop with background work still running";

struct Evidence {
    turn_id: String,
    at: i64,
    /// 記下之後 agy 是否又動過（working）。動過再回 idle ＝新的 idle，證據解除。
    saw_working: bool,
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

/// 插話之後最多等這麼久就不再管 statusLine 是不是插話前的：遠端主機的時鐘慢時，時間比不出先後。
const INSERT_SETTLE_MS: i64 = 60_000;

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

    /// 主對話停在輸入框：閒置、沒有待確認的工具，而且不是插話之前的舊狀態。
    pub fn is_waiting_for_input(&self) -> bool {
        self.agent_state.as_deref() == Some("idle") && !self.tool_confirmation_pending && !self.before_insert(now_ms())
    }

    fn before_insert(&self, now: i64) -> bool {
        self.inserted_at > 0 && self.reported_at < self.inserted_at && now - self.inserted_at < INSERT_SETTLE_MS
    }

    pub fn is_stale(&self, now: i64) -> bool {
        now - self.reported_at >= STALE_AFTER_SECS * 1000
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

/// 收到 `fullyIdle:false`：這個 run 的這個 turn 還沒完全閒置。
pub fn mark_not_idle(run_id: &str, turn_id: &str) {
    lock().insert(run_id.to_string(), Evidence { turn_id: turn_id.to_string(), at: now_ms(), saw_working: false });
}

/// 同 run 的 `fullyIdle:true` Stop（或回合已收）：同時解除 Stop 的 `fullyIdle:false` 與過時的 statusLine 忙碌狀態，
/// 避免遠端 spool 未在 TurnComplete 後補送 `idle` statusLine 時讓排隊通知（如 child 完成回報）永久卡死。
///
/// 留一筆空的而不是拿掉：拿掉的話 [`hydrate`] 會把 DB 裡那份過時的忙碌狀態接回來。
pub fn clear(run_id: &str) {
    lock().remove(run_id);
    live_lock().insert(run_id.to_string(), LiveState { reported_at: now_ms(), ..Default::default() });
}

/// [`clear`] 之外把 `runs.status_json` 存著的那一份也改成閒置、零工作：只清記憶體的話，daemon 重啟後 [`hydrate`] 會把回合結束前的
/// 背景工作接回來擋住佇列。回報時間不動，之後的 statusLine 照樣比得出先後。
pub async fn clear_stored(db: &sqlx::SqlitePool, run_id: &str) -> sqlx::Result<()> {
    clear(run_id);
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

/// daemon 重啟後記憶體是空的：這個 run 還沒有任何 statusLine 記錄時，從 `runs.status_json` 接回最後一筆。
pub fn hydrate(run: &am_base::db::Run) {
    let mut live = live_lock();
    if live.contains_key(&run.id) {
        return;
    }
    if let Some(state) = LiveState::from_status_json(run.status_json.as_deref()) {
        live.insert(run.id.clone(), state);
    }
}

/// 把回報時間記進要存的 `status_json`。狀態沒變就沿用上次的時間（三十秒內），不為了時間欄位每筆都重寫。
pub fn stamp_reported_at(rich: &str, prev: Option<&str>, reported_at: Option<chrono::DateTime<chrono::Utc>>) -> String {
    let Ok(mut v) = serde_json::from_str::<Value>(rich) else { return rich.to_string() };
    let at = reported_at.map_or_else(now_ms, |t| t.timestamp_millis().min(now_ms()));
    let (old, new) = (LiveState::from_status_json(prev), LiveState::from_status_json(Some(rich)));
    let keep = old.filter(|o| {
        new.is_some_and(|n| LiveState { reported_at: o.reported_at, ..n } == *o) && (0..30_000).contains(&(at - o.reported_at))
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

/// 這個 run 最近一次忙碌證據（statusLine 或 `fullyIdle:false`）的時間，與證據有沒有說背景還有工作（計數或 `fullyIdle:false`）。沒有忙碌證據回 `None`。
pub fn busy_evidence(run_id: &str) -> Option<(i64, bool)> {
    let stop = lock().get(run_id).map(|e| e.at);
    let live = live_lock().get(run_id).filter(|s| s.is_busy()).map(|s| (s.reported_at, s.task_count > 0));
    match (live, stop) {
        (Some((at, _)), Some(stop)) => Some((at.max(stop), true)),
        (None, Some(stop)) => Some((stop, true)),
        (live, None) => live,
    }
}

/// 回合還在等背景工作、主對話閒置（#2266）：statusLine 說 idle、沒有待確認，而且還有背景工作（計數或這個 turn 的 `fullyIdle:false`）。
pub(super) fn waiting_on_background(run_id: &str, turn_id: &str) -> Option<LiveState> {
    let state = live_state(run_id)?;
    (state.is_waiting_for_input() && (state.task_count > 0 || lock().get(run_id).is_some_and(|e| e.turn_id == turn_id))).then_some(state)
}

/// 收到 agy `statusLine`（`state`）：更新這個 run 的即時 `agent_state`、`task_count`、`pending_input_count`、`tool_confirmation_pending`。
/// 若 statusLine 顯示已回到完全閒置（`agent_state == "idle"` 且 `task_count == 0` 且無待確認），順手解除先前 `fullyIdle:false` 的暫存證據，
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
    let fully_idle = state.is_fully_idle();
    {
        let mut live = live_lock();
        if reported_at.is_some() && live.get(run_id).is_some_and(|prev| prev.agent_state.is_some() && prev.reported_at > state.reported_at) {
            return false;
        }
        state.inserted_at = live.get(run_id).map_or(0, |prev| prev.inserted_at);
        live.insert(run_id.to_string(), state);
    }
    if fully_idle {
        lock().remove(run_id);
    }
    true
}

/// 讀取這個 run 最近一次 statusLine 記下的狀態（沒有收過 statusLine 回 `None`）。
pub fn live_state(run_id: &str) -> Option<LiveState> {
    live_lock().get(run_id).cloned()
}

/// 這個 run 的 statusLine 是否回報正在等待工具權限確認（`tool_confirmation_pending == true`）。
pub fn tool_confirmation_pending(run_id: &str) -> bool {
    live_lock().get(run_id).is_some_and(|s| s.tool_confirmation_pending)
}

/// herdr 的狀態事件／每輪掃描：記下 agy 又 working 過。
pub fn note_status(run_id: &str, agent_status: &str) {
    if agent_status == "working" {
        if let Some(e) = lock().get_mut(run_id) {
            e.saw_working = true;
        }
    }
}

/// [`holds`] 的唯讀版：只回答，不解除任何證據。診斷用。
pub fn is_held(run_id: &str, turn_id: &str) -> bool {
    live_lock().get(run_id).is_some_and(LiveState::is_busy)
        || lock().get(run_id).is_some_and(|e| e.turn_id == turn_id && !e.saw_working)
}

/// 這個 turn 還有未解除的 `fullyIdle:false` 證據或 statusLine 忙碌證據嗎。看到「working 之後又 idle」（且 statusLine 也沒說還在忙）就順手解除並回 `false`。
pub fn holds(run_id: &str, turn_id: &str) -> bool {
    if live_lock().get(run_id).is_some_and(LiveState::is_busy) {
        return true;
    }
    let mut m = lock();
    match m.get(run_id) {
        Some(e) if e.turn_id == turn_id => {
            if e.saw_working {
                m.remove(run_id);
                false
            } else {
                true
            }
        }
        _ => false,
    }
}

/// 終端收尾（備援、閒置收尾）該不該放手：statusLine 顯示還在忙（`task_count > 0`／`agent_state != idle`／`tool_confirmation_pending`）、
/// `fullyIdle:false` 證據未解除，或畫面結構上還在忙。
/// 畫面底部的 `N task(s) · /tasks` 也擋（#2266）：daemon 重啟後 statusLine 可能一筆都還沒來。
pub fn should_hold(run: &am_base::db::Run, turn_id: &str, screen: &str) -> bool {
    hydrate(run);
    holds(&run.id, turn_id) || am_base::agy_screen::is_busy(screen) || tasks_on_screen(screen) > 0
}

/// 畫面底部標的背景工作數；`screen` 可以帶 ANSI（[`super::delivery::read_composer`] 讀回來的就是）。
pub(super) fn tasks_on_screen(screen: &str) -> u32 {
    crate::background_jobs::parse("agy", &plain(screen))
}

pub(super) fn plain(screen: &str) -> String {
    screen.lines().map(am_base::composer_parse::strip_ansi).collect::<Vec<_>>().join("\n")
}

pub fn retain_runs(active: &[String]) {
    lock().retain(|id, _| active.contains(id));
    live_lock().retain(|id, _| active.contains(id));
}

/// 測試用：模擬 daemon 重啟，這個 run 的記憶體證據全部不見。
#[cfg(feature = "test-hooks")]
pub fn forget_for_test(run_id: &str) {
    lock().remove(run_id);
    live_lock().remove(run_id);
}
