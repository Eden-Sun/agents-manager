//! claude 回合被「暫時性」API 錯誤截斷（`Connection lost mid-response`、529、5xx、逾時…）時，daemon 自動補一句續行提示。
//!
//! `turn_error::capture` 把回合收成 failed、釘上 `runs.turn_error` 之後就停在那裡，要人手動打「繼續」。這裡在 capture 之後
//! [`arm`] 一個記憶體裡的等待（排程與防重沿用 `resume_nudge` 的做法），等 [`WAIT`] 之後全部成立才排一則 queued 回合：
//! - 仍是同一個 run、`running`、畫面 `idle`（不是 working／blocked）、`turn_error` 還在；
//! - 沒有回合在飛、佇列是空的、被截斷的那一回合仍是這個 run 的最後一回合（這段期間沒有任何新回合）；
//! - 使用者沒有從網頁中斷過（`interrupt_grace`）。
//!
//! 只認暫時性（[`is_transient`]）：撞額度、模型滿載、資安過濾、4xx 一律不補。同一個被截斷的回合只補一次
//! （`client_request_id = api-error-nudge:<turn_id>`）；補出去的那一輪又被截斷，不再補（看被截斷回合的 crid 前綴）。
//! 只有 claude；本機遠端都行（只靠畫面與 DB）。等待在這個行程的記憶體裡，daemon 重啟就不補。
//!
//! 有 hook 的 claude 不走 poller 的備援計時器：`StopFailure` 直接把回合收成 failed。那條路在 commit 之後叫
//! [`after_stop_failure`]，在背景照 [`CAPTURE_DELAYS`] 重讀畫面（錯誤列可能比 hook 晚畫出來），讀到才 capture＋arm。

use super::s6_ports::{ResumeNudgeContext, TurnErrorContext};
use super::*;
use std::collections::HashMap;
use std::sync::{Mutex, OnceLock};
use std::time::Duration;

/// `client_request_id` 前綴，後面接被截斷的回合 id。
pub const CRID_PREFIX: &str = "api-error-nudge:";

/// 錯誤被記下之後等這麼久才確認、才補。
pub const WAIT: Duration = Duration::from_secs(30);

/// `StopFailure` 之後重讀畫面的間隔（逐次累加）：hook 常比畫面上的錯誤列先到。
pub const CAPTURE_DELAYS: [Duration; 4] = [Duration::from_secs(1), Duration::from_secs(2), Duration::from_secs(4), Duration::from_secs(8)];

fn nudge_text(reason: &str) -> String {
    format!(
        "[來自 AG Man daemon] 上一輪回應被 API 斷線截斷（{reason}）。請先確認最後一個工具的實際結果，再接著把原本的工作做完；如果已經做完，簡短回報即可。"
    )
}

/// 第一個 `code` 之前、之後都不是數字的位置存在嗎（`503` 不吃 `15032`）。
fn has_code(s: &str, code: &str) -> bool {
    s.match_indices(code).any(|(i, _)| {
        let before = s[..i].chars().next_back().is_none_or(|c| !c.is_ascii_digit());
        let after = s[i + code.len()..].chars().next().is_none_or(|c| !c.is_ascii_digit());
        before && after
    })
}

/// 純規則：`runs.turn_error` 這一行是不是暫時性的 API 錯誤（重試或接著做有機會成功）。
pub fn is_transient(line: &str) -> bool {
    let l = line.to_lowercase();
    if crate::turn_error::kind_of(line) != "api_error" || crate::turn_error::is_quota_limit(line) {
        return false;
    }
    if l.contains("資安過濾") || l.contains("can’t be shown") || l.contains("can't be shown") {
        return false;
    }
    if ["invalid_request", "authentication", "permission", "unauthorized", "forbidden", "not_found", "rate limit", "rate_limit", "quota", "credit balance"]
        .iter()
        .any(|k| l.contains(k))
    {
        return false;
    }
    if (400..500).any(|c| has_code(&l, &c.to_string())) {
        return false;
    }
    ["connection lost", "connection error", "overloaded", "econnreset", "timeout", "timed out", "socket hang up", "etimedout"]
        .iter()
        .any(|k| l.contains(k))
        || ["529", "500", "502", "503", "504"].iter().any(|c| has_code(&l, c))
}

/// 原因摘要：去掉前導記號、截到 80 字。
fn summary(line: &str) -> String {
    let s = line.trim().trim_start_matches(['⏺', '●', '•', '■', crate::capture::claude::NOTICE_MARK]).trim();
    let s: String = s.chars().take(80).collect();
    s.trim().to_string()
}

struct Armed {
    run_id: String,
    turn_id: String,
    reason: String,
    at: chrono::DateTime<chrono::Utc>,
}

#[derive(Default)]
struct State {
    armed: HashMap<String, Armed>,
    /// 每顆 bot 最後處理過（排過、取消、或判定不補）的被截斷回合：capture 在同一個畫面上會重複呼叫，不重複 arm。
    handled: HashMap<String, String>,
    /// `StopFailure` 收掉回合後、還在等畫面錯誤列的 run（bot → run）。
    pending: HashMap<String, String>,
}

fn state() -> &'static Mutex<State> {
    static S: OnceLock<Mutex<State>> = OnceLock::new();
    S.get_or_init(Default::default)
}

fn lock() -> std::sync::MutexGuard<'static, State> {
    state().lock().unwrap_or_else(|e| e.into_inner())
}

/// 不在 `live` 裡的 bot 不留記憶體帳。
pub fn retain_bots(live: &[String]) {
    let mut g = lock();
    g.armed.retain(|id, _| live.contains(id));
    g.handled.retain(|id, _| live.contains(id));
    g.pending.retain(|id, _| live.contains(id));
}

/// hook 收到 `StopFailure`（API 類）並把回合收成 failed 之後叫（不持鎖也行）：在背景補 `turn_error::capture` 與 [`arm`]。
pub fn after_stop_failure<C: TurnErrorContext + ResumeNudgeContext>(app: &C, bot_id: &str, run_id: &str) {
    lock().pending.insert(bot_id.to_string(), run_id.to_string());
    if cfg!(any(test, feature = "test-hooks")) {
        return;
    }
    let app = (*app).clone();
    let bot_id = bot_id.to_string();
    let run_id = run_id.to_string();
    tokio::spawn(Box::pin(async move {
        capture_after_stop_failure(&app, &bot_id, &run_id, &CAPTURE_DELAYS).await;
    }));
}

/// 測試看得到 [`after_stop_failure`] 記下的 run。
pub fn pending_capture(bot_id: &str) -> Option<String> {
    lock().pending.get(bot_id).cloned()
}

/// 每等一段就持 bot 鎖讀一次畫面：讀到錯誤列就 capture＋[`arm`] 回 `true`；這期間又來一次 `StopFailure`（換了 run）就讓給新的。
pub async fn capture_after_stop_failure<C: TurnErrorContext + ResumeNudgeContext>(app: &C, bot_id: &str, run_id: &str, delays: &[Duration]) -> bool {
    for delay in delays {
        tokio::time::sleep(*delay).await;
        let bot_lock = app.bot_lock(bot_id).await;
        let _g = bot_lock.lock_owned().await;
        if lock().pending.get(bot_id).map(String::as_str) != Some(run_id) {
            return false;
        }
        match crate::turn_error::capture(app, bot_id, run_id).await {
            Ok(true) => {
                lock().pending.remove(bot_id);
                arm(app, bot_id, run_id).await;
                return true;
            }
            Ok(false) => {}
            Err(e) => tracing::debug!(bot = bot_id, run = run_id, error = ?e, "turn error capture after StopFailure failed"),
        }
    }
    let mut g = lock();
    if g.pending.get(bot_id).map(String::as_str) == Some(run_id) {
        g.pending.remove(bot_id);
    }
    tracing::info!(bot = bot_id, run = run_id, "StopFailure left no API error line on screen; no continue nudge");
    false
}

/// `capture` 之後叫（呼叫端持 bot 鎖）：這個 run 現在釘著暫時性錯誤、最後一回合不是 nudge 自己的，就記成候選並排 [`WAIT`] 後的確認。
pub async fn arm(app: &impl ResumeNudgeContext, bot_id: &str, run_id: &str) {
    let Ok(Some(bot)) = db::bot(app.db(), bot_id).await else { return };
    if bot.kind != "claude" {
        return;
    }
    let Ok(Some(run)) = db::run(app.db(), run_id).await else { return };
    let Some(line) = run.turn_error.as_deref().filter(|l| is_transient(l)) else { return };
    let turn: Option<db::Turn> = sqlx::query_as("SELECT * FROM turns WHERE run_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1")
        .bind(run_id)
        .fetch_optional(app.db())
        .await
        .ok()
        .flatten();
    let Some(turn) = turn else { return };
    if lock().handled.get(bot_id) == Some(&turn.id) {
        return;
    }
    if turn.client_request_id.as_deref().is_some_and(|c| c.starts_with(CRID_PREFIX)) {
        lock().handled.insert(bot_id.to_string(), turn.id.clone());
        tracing::info!(bot = %bot.name, run = run_id, turn = %turn.id, "the nudge itself was cut short by an API error; not nudging again");
        return;
    }
    {
        let mut g = lock();
        g.handled.insert(bot_id.to_string(), turn.id.clone());
        g.armed.insert(
            bot_id.to_string(),
            Armed { run_id: run_id.to_string(), turn_id: turn.id.clone(), reason: summary(line), at: chrono::Utc::now() },
        );
    }
    tracing::info!(bot = %bot.name, run = run_id, turn = %turn.id, error = line, "transient API error; a continue nudge follows if the bot sits idle");
    schedule(app, bot_id, &turn.id);
}

/// 測試裡不排：測試直接叫 [`check`]。
fn schedule<C: ResumeNudgeContext>(app: &C, bot_id: &str, turn_id: &str) {
    if cfg!(any(test, feature = "test-hooks")) {
        return;
    }
    let app = (*app).clone();
    let bot_id = bot_id.to_string();
    let turn_id = turn_id.to_string();
    tokio::spawn(Box::pin(async move {
        tokio::time::sleep(WAIT).await;
        let bot_lock = app.bot_lock(&bot_id).await;
        let _g = bot_lock.lock_owned().await;
        let still_armed = lock().armed.get(&bot_id).is_some_and(|a| a.turn_id == turn_id);
        if still_armed {
            check(&app, &bot_id).await;
        }
    }));
}

async fn verdict(app: &impl crate::capabilities::Db, bot_id: &str, a: &Armed) -> Result<(), &'static str> {
    let Ok(Some(run)) = db::active_run(app.db(), bot_id).await else { return Err("no active run") };
    if run.id != a.run_id || run.state != "running" {
        return Err("the run changed");
    }
    if run.agent_status != "idle" {
        return Err("the bot is not idle");
    }
    if run.turn_error.as_deref().is_none_or(|e| e.trim().is_empty()) {
        return Err("the error was cleared (a new turn started)");
    }
    if super::interrupt_grace::hold_of(bot_id).is_some_and(|at| at >= a.at) {
        return Err("the user interrupted");
    }
    if db::in_flight_turn(app.db(), &run.id).await.map_err(|_| "db error")?.is_some() {
        return Err("a turn is in flight");
    }
    let conv = db::conversation_id(app.db(), bot_id).await.map_err(|_| "db error")?;
    let (queued, last): (i64, Option<String>) = sqlx::query_as(
        "SELECT (SELECT COUNT(*) FROM turns WHERE conversation_id = ? AND status = 'queued'),
                (SELECT id FROM turns WHERE run_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1)",
    )
    .bind(&conv)
    .bind(&run.id)
    .fetch_one(app.db())
    .await
    .map_err(|_| "db error")?;
    if queued > 0 {
        return Err("a prompt is queued");
    }
    if last.as_deref() != Some(a.turn_id.as_str()) {
        return Err("a new turn was sent meanwhile");
    }
    Ok(())
}

/// 使用者中斷時立刻取消，避免共用的 interrupt hold 被其他流程清除。
pub fn cancel(bot_id: &str) {
    lock().armed.remove(bot_id);
}

/// [`WAIT`] 到了：條件都還成立就排續行提示。回 `true`＝排進去了（呼叫端持 bot 鎖）。
pub async fn check(app: &impl ResumeNudgeContext, bot_id: &str) -> bool {
    let Some(a) = lock().armed.remove(bot_id) else { return false };
    if let Err(why) = verdict(app, bot_id, &a).await {
        tracing::info!(bot = %bot_id, run = %a.run_id, why, "api error nudge cancelled");
        return false;
    }
    let Ok(conv) = db::conversation_id(app.db(), bot_id).await else { return false };
    let crid = format!("{CRID_PREFIX}{}", a.turn_id);
    match app.queue_nudge(&conv, bot_id, &nudge_text(&a.reason), &crid, crate::agent_relay::DAEMON_SENDER).await {
        Ok(out) => {
            tracing::info!(bot = %bot_id, run = %a.run_id, turn = %out.turn_id, "queued a continue nudge after a transient API error");
            app.schedule_queue_flush(bot_id);
            true
        }
        Err(e) => {
            tracing::info!(bot = %bot_id, run = %a.run_id, error = ?e, "api error nudge not queued");
            false
        }
    }
}

#[cfg(test)]
mod pure_tests {
    use super::*;

    #[test]
    fn only_transient_errors_count() {
        for l in [
            "API Error: Connection lost mid-response. Please try again.",
            "API Error: Connection error.",
            "API Error: 529 {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}",
            "API Error: Overloaded",
            "API Error: 500 Internal server error",
            "API Error: 502 Bad Gateway",
            "API Error: 503 Service Unavailable",
            "API Error: 504 Gateway Timeout",
            "API Error: Request timed out.",
            "API Error: read ECONNRESET",
            "API Error: timeout of 600000ms exceeded",
        ] {
            assert!(is_transient(l), "{l}");
        }
        for l in [
            "You've reached your Fable limit. Run /usage-credits to continue.",
            "You've hit your session limit · resets 3pm",
            "模型目前滿載，請換模型或稍後再試（Selected model is at capacity. Please try a different model.）",
            "OpenAI 資安過濾擋掉了這次回覆，請改寫請求、避開觸發的內容後重送（This content can’t be shown）",
            "API Error: 400 {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"bad\"}}",
            "API Error: 401 authentication_error",
            "API Error: 403 Forbidden",
            "API Error: 429 rate limit",
            "API Error: 404 not_found_error",
            "API Error: 15032 something",
            "",
        ] {
            assert!(!is_transient(l), "{l}");
        }
    }

    #[test]
    fn summary_is_trimmed() {
        assert_eq!(summary("⏺ API Error: Connection lost"), "API Error: Connection lost");
        assert_eq!(summary(&"x".repeat(200)).chars().count(), 80);
    }
}

