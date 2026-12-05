//! agy 回合還在等背景工作時，把使用者自己排著的那一則插進去（#2266，SPEC §12a.14）。
//!
//! 計時器、cron 或背景指令掛著時 agy 的 Stop 一直是 `fullyIdle:false`，回合不收、排隊也不放，使用者等於被鎖在門外。
//! agy 這時其實在空的輸入框等著，真機（1.5.22）驗過：打字進去它照常回，也能照要求取消排程，回合到最後那則 `fullyIdle:true` 才結束。
//!
//! - **不收原回合、不開新回合**：排著的那一則改記成原回合的補充（`sent_via = 'supplement'`），自己那筆 queued 回合拿掉。
//! - **只有使用者自己送的**（呼叫端 `queue::queued_from_the_user`）；交辦、`--expect-result`、daemon 通知照舊等完全閒置。
//! - **不看等了多久，只看有沒有相反的證據**：最後一筆 statusLine 是閒置，之後沒有同一段對話又開始工作的 hook（先收一次 spool）、
//!   對話紀錄沒有再寫、畫面連讀兩次一樣而且是空的輸入框。任何一項不成立或讀不到就排隊，原因給泡泡看（[`held`]）。
//! - **先記帳再打字**：沿用 codex steer 的 `codex_steers`（同一個 (bot, client_request_id) 只打一次）。打完才記不進去、或 daemon 在中間
//!   死掉，下一次 flush 由 [`recover`] 接手，只補記、不重打；證不出送達就寫一則說明，不重送。
//!
//! 呼叫端持有 bot 鎖。

use super::s6_ports::QueueContext;
use super::*;
use std::collections::HashMap;
use std::sync::{Mutex, OnceLock};

const RECHECK: Duration = Duration::from_secs(15);
/// 插話前兩次讀畫面隔多久。
const SCREEN_SETTLE: Duration = Duration::from_millis(800);
const UNKNOWN_NOTE: &str = "剛才那則補充可能已經打進 agy 的終端，但證不出它有沒有收到；不會自動重送，請到終端確認。";
const CONFIRMED_NOTE: &str = "剛才那則補充確認送達：agy 已經收到。";

/// 正在插話的 run → 要插進去的回合。打字前最後一次讀畫面（[`super::delivery::composer_ready`]）靠它多驗插話的條件。
fn inserting() -> &'static Mutex<HashMap<String, String>> {
    static S: OnceLock<Mutex<HashMap<String, String>>> = OnceLock::new();
    S.get_or_init(Default::default)
}

struct Inserting<'a>(&'a str);

impl<'a> Inserting<'a> {
    fn begin(run_id: &'a str, turn_id: &str) -> Self {
        inserting().lock().unwrap_or_else(|e| e.into_inner()).insert(run_id.to_string(), turn_id.to_string());
        Self(run_id)
    }
}

impl Drop for Inserting<'_> {
    fn drop(&mut self) {
        inserting().lock().unwrap_or_else(|e| e.into_inner()).remove(self.0);
    }
}

/// 每個 run 最近一次不能插話的理由（給泡泡看的代碼）。
fn held_runs() -> &'static Mutex<HashMap<String, &'static str>> {
    static S: OnceLock<Mutex<HashMap<String, &'static str>>> = OnceLock::new();
    S.get_or_init(Default::default)
}

/// 使用者排著的那一則現在為什麼插不進去；沒有被擋回 `None`。
pub fn held(run_id: &str) -> Option<&'static str> {
    held_runs().lock().unwrap_or_else(|e| e.into_inner()).get(run_id).copied()
}

pub(super) fn retain_runs(active: &[String]) {
    held_runs().lock().unwrap_or_else(|e| e.into_inner()).retain(|id, _| active.contains(id));
}

async fn note_held<C: QueueContext>(app: &C, run: &db::Run, why: Option<&'static str>) {
    let code = why.map(|why| match why {
        "statusline_not_waiting" | "foreground_busy" | "newer_hook" | "transcript_grew" | "screen_moving" => "working",
        "herdr_not_idle" => "working",
        "shortcuts_help_open" | "feedback_survey_open" => "terminal_input",
        "herdr_unreadable" => "terminal_unreadable",
        "composer_not_empty" | "composer_busy" | "pane_not_ready" => "terminal_input",
        "no_pane" | "host_unreachable" | "pane_unreadable" | "composer_unreadable" => "terminal_unreadable",
        "hooks_unavailable" | "transcript_unreadable" => why,
        _ => "checking",
    });
    let before = {
        let mut m = held_runs().lock().unwrap_or_else(|e| e.into_inner());
        match code {
            Some(code) => m.insert(run.id.clone(), code),
            None => m.remove(&run.id),
        }
    };
    if before != code {
        app.bot_status_changed(&run.bot_id).await;
    }
}

/// 正在插話的 run 這一刻不能再打字的理由；不是插話（一般派送）回 `None`。
pub(super) fn refuses(run_id: &str, screen: &str) -> Option<&'static str> {
    let turn_id = inserting().lock().unwrap_or_else(|e| e.into_inner()).get(run_id).cloned()?;
    at_rest(screen).err().or_else(|| super::agy_busy::waiting_on_background(run_id, &turn_id).is_none().then_some("statusline_not_waiting"))
}

/// 畫面停在空的輸入框，沒有選單、沒有前景 spinner。
fn at_rest(screen: &str) -> Result<(), &'static str> {
    if super::delivery::box_state("agy", screen) != super::delivery::BoxState::Empty || crate::tui_prompts::awaits_menu_choice(screen) {
        return Err("composer_not_empty");
    }
    if am_base::agy_screen::foreground_busy(screen) { Err("foreground_busy") } else { Ok(()) }
}

/// `since`（最後一筆閒置回報，那台的鐘）之後，同一段主對話有沒有又開始工作的 hook。
async fn worked_since(db: &sqlx::SqlitePool, run: &db::Run, conversation: &str, since: i64) -> sqlx::Result<bool> {
    let fired: Vec<Option<String>> = sqlx::query_scalar(
        "SELECT json_extract(body_json, '$.received_at') FROM hook_events
          WHERE bot_id = ? AND provider = 'agy'
            AND COALESCE(json_extract(body_json, '$.payload.hookEventName'), json_extract(body_json, '$.payload.hook_event_name')) IN ('PreInvocation','PreToolUse','PostToolUse')
            AND COALESCE(json_extract(body_json, '$.payload.conversationId'), json_extract(body_json, '$.payload.conversation_id')) = ?
          ORDER BY rowid DESC LIMIT 50",
    )
    .bind(&run.bot_id)
    .bind(conversation)
    .fetch_all(db)
    .await?;
    Ok(fired.into_iter().flatten().filter_map(|t| chrono::DateTime::parse_from_rfc3339(&t).ok()).any(|t| t.timestamp_millis() > since))
}

/// 現在為什麼不能插話；`Ok` 帶回要用的 client。讀不到一律不准，照舊排隊。
async fn admit<C: QueueContext>(app: &C, run: &db::Run, current: &db::Turn) -> Result<RunClient, &'static str> {
    if current.delivery != "ok" {
        return Err("turn_not_delivered");
    }
    let state = super::agy_busy::waiting_on_background(&run.id, &current.id).ok_or("statusline_not_waiting")?;
    let pane = run.pane_id.as_deref().map(str::trim).filter(|p| !p.is_empty()).ok_or("no_pane")?;
    let client = client_for_run(app, run).await.map_err(|_| "host_unreachable")?;
    let read = || async { super::delivery::read_composer(&client, pane).await.map_err(|_| "pane_unreadable") };
    let before = read().await?;
    at_rest(&before)?;
    quiet_since(app, run, state.reported_at).await?;
    tokio::time::sleep(pane_settle(SCREEN_SETTLE)).await;
    let screen = read().await?;
    at_rest(&screen)?;
    if screen != before {
        return Err("screen_moving");
    }
    #[cfg(feature = "test-hooks")]
    super::race_point::hit("agy_insert_after_screen", &run.bot_id).await;
    unchanged(app, run, &current.id).await?;
    Ok(client)
}

pub(super) fn is_inserting(run_id: &str) -> bool {
    inserting().lock().unwrap_or_else(|e| e.into_inner()).contains_key(run_id)
}

/// 插話送任何鍵之前的最後一關（[`super::delivery::type_text`] 讀到打字前的畫面之後呼叫）：survey、快捷鍵說明、對話框一律不按鍵，
/// herdr 直接說這顆 pane 不是 idle／done 也不打，之後的 hook、對話紀錄、run 與回合再查一次。不是插話回 `None`，一般派送照舊。
pub(super) fn refuse_before_typing<'a, C: QueueContext>(
    app: &'a C,
    client: &'a RunClient,
    run: &'a db::Run,
    pane: &'a str,
    screen: &'a str,
) -> impl std::future::Future<Output = Option<&'static str>> + 'a {
    Box::pin(refuse_before_typing_body(app, client, run, pane, screen))
}

/// 畫面本身不能插話的理由（同步，不等任何東西）；插話前後各看一次。
pub(super) fn screen_refusal(run_id: &str, screen: &str) -> Option<&'static str> {
    if crate::agy_screen::shortcuts_help_open(screen) {
        return Some("shortcuts_help_open");
    }
    if crate::agy_screen::feedback_survey_open(screen) {
        return Some("feedback_survey_open");
    }
    if let Some(dialog) = crate::agy_screen::blocking_dialog(screen) {
        return Some(dialog.reason());
    }
    refuses(run_id, screen)
}

async fn refuse_before_typing_body<C: QueueContext>(app: &C, client: &RunClient, run: &db::Run, pane: &str, screen: &str) -> Option<&'static str> {
    let turn_id = inserting().lock().unwrap_or_else(|e| e.into_inner()).get(&run.id).cloned()?;
    if let Some(why) = screen_refusal(&run.id, screen) {
        return Some(why);
    }
    match client.pane_get(pane).await {
        Ok(Some(info)) if matches!(info.agent_status, Some(am_base::herdr::AgentStatus::Idle | am_base::herdr::AgentStatus::Done)) => {}
        Ok(_) => return Some("herdr_not_idle"),
        Err(_) => return Some("herdr_unreadable"),
    }
    let Some(state) = super::agy_busy::waiting_on_background(&run.id, &turn_id) else { return Some("statusline_not_waiting") };
    #[cfg(feature = "test-hooks")]
    super::race_point::hit("agy_insert_refuse_waiting", &run.bot_id).await;
    if let Err(why) = quiet_since(app, run, state.reported_at).await {
        return Some(why);
    }
    unchanged(app, run, &turn_id).await.err()
}

/// 自上一則閒置回報之後，這段主對話沒有新的 hook、對話紀錄沒有增長。
async fn quiet_since<C: QueueContext>(app: &C, run: &db::Run, reported_at: i64) -> Result<(), &'static str> {
    let conversation = run.native_session_id.as_deref().ok_or("transcript_unreadable")?;
    match app.collect_hooks(&run.bot_id).await {
        Ok(true) => {}
        Ok(false) => return Err("hooks_pending"),
        Err(error) => {
            tracing::debug!(run = %run.id, %error, "agy hooks could not be collected before an insert");
            return Err("hooks_unavailable");
        }
    }
    if worked_since(app.db(), run, conversation, reported_at).await.map_err(|_| "hooks_unavailable")? {
        return Err("newer_hook");
    }
    let host = db::bot_host(app.db(), &run.bot_id).await.map_err(|_| "host_unreachable")?;
    if super::agy_session::last_write(app, run, &host).await.ok_or("transcript_unreadable")? > reported_at {
        return Err("transcript_grew");
    }
    Ok(())
}

/// 送鍵前後 run 與回合都還是同一個：仍在執行、閒置、同一個 pane 與對話，而且插話的回合還是那一筆。
async fn unchanged<C: QueueContext>(app: &C, run: &db::Run, turn_id: &str) -> Result<(), &'static str> {
    let now = db::run(app.db(), &run.id).await.ok().flatten().ok_or("run_unreadable")?;
    if now.state != "running" || now.agent_status != "idle" || now.pane_id != run.pane_id || now.native_session_id != run.native_session_id {
        return Err("run_changed");
    }
    let turn = db::in_flight_turn(app.db(), &run.id).await.ok().flatten().ok_or("turn_unreadable")?;
    if turn.id != turn_id || turn.delivery != "ok" {
        return Err("turn_changed");
    }
    Ok(())
}

/// 使用者這一刻打的那一則：別的 bot 以使用者名義轉來的、排程到點送的都不算（排程還要靠自己那筆回合記結果）。
async fn typed_by_the_user(app: &impl crate::capabilities::Db, turn_id: &str) -> Result<bool, sqlx::Error> {
    sqlx::query_scalar(
        "SELECT NOT EXISTS(SELECT 1 FROM messages WHERE turn_id = ? AND role = 'user' AND relay_from IS NOT NULL)
            AND NOT EXISTS(SELECT 1 FROM schedule_occurrences WHERE turn_id = ?)",
    )
    .bind(turn_id)
    .bind(turn_id)
    .fetch_one(app.db())
    .await
}

/// 試著把 `queued`（使用者自己排的）插進 `current`。條件不齊就留在佇列、稍後再看，不花送達重試。
pub(super) fn insert<'a, C: QueueContext>(
    app: &'a C,
    bot: &'a db::Bot,
    run: &'a db::Run,
    current: &'a db::Turn,
    queued: &'a db::Turn,
) -> impl std::future::Future<Output = anyhow::Result<()>> + 'a {
    Box::pin(insert_body(app, bot, run, current, queued))
}

async fn insert_body<C: QueueContext>(app: &C, bot: &db::Bot, run: &db::Run, current: &db::Turn, queued: &db::Turn) -> anyhow::Result<()> {
    if !typed_by_the_user(app, &queued.id).await? {
        return Ok(());
    }
    super::agy_busy::restore(app.db(), run).await?;
    let ready = match app.pane_ready_for_prompt(bot, run, &queued.conversation_id).await {
        Ok(()) => admit(app, run, current).await,
        Err(_) => Err("pane_not_ready"),
    };
    let client = match ready {
        Ok(client) => client,
        Err(why) => {
            tracing::debug!(bot = %bot.id, turn = %queued.id, why, "agy 還不能插話：留在佇列");
            note_held(app, run, Some(why)).await;
            schedule_flush_retry(app, &bot.id, RECHECK);
            return Ok(());
        }
    };
    let Some(request_id) = queued.client_request_id.as_deref() else { return Ok(()) };
    let key = (bot.id.clone(), request_id.to_string());
    let (shown, shown_reply): (String, Option<String>) = sqlx::query_as("SELECT content, reply_quote_json FROM messages WHERE turn_id = ? AND role = 'user' ORDER BY created_at, rowid LIMIT 1")
        .bind(&queued.id)
        .fetch_one(app.db())
        .await?;
    super::codex_steer::open_pending(app.db(), &key, &current.id, &shown, am_base::reply_quote::parse(shown_reply.as_deref()).as_ref()).await?;
    #[cfg(feature = "test-hooks")]
    super::race_point::hit("agy_insert_before_typing", &bot.id).await;
    let text = queued.prompt_text.clone().unwrap_or_default();
    let not_sent = |reason: &'static str| tracing::info!(bot = %bot.id, turn = %queued.id, reason, "插話一個字都沒打進去：留在佇列，稍後再試");
    let typing = Inserting::begin(&run.id, &current.id);
    let delivery = match app.deliver_queued_prompt(&client, run, bot, &text, true, false).await {
        Ok(Delivered::Submitted) => "ok",
        Ok(Delivered::Handed | Delivered::Unverified) => "unverified",
        Ok(Delivered::Unproven(why)) => {
            tracing::warn!(bot = %bot.id, turn = %queued.id, why, "插話送出了，但證不出來");
            "unknown"
        }
        Ok(Delivered::NotAttempted { reason, .. }) => {
            not_sent(reason);
            note_held(app, run, Some(reason)).await;
            super::codex_steer::forget_pending(app, &key).await;
            schedule_flush_retry(app, &bot.id, RECHECK);
            return Ok(());
        }
        Err(e) if crate::herdr::never_applied(&e) => {
            not_sent("pane_send_refused");
            super::codex_steer::forget_pending(app, &key).await;
            schedule_flush_retry(app, &bot.id, RECHECK);
            return Ok(());
        }
        Err(error) => {
            tracing::warn!(bot = %bot.id, turn = %queued.id, %error, "插話打字沒有回應，不知道送出了沒有");
            "unknown"
        }
    };
    drop(typing);
    super::agy_busy::note_inserted(&run.id);
    note_held(app, run, None).await;
    if let Err(error) = super::codex_steer::record_delivery(app.db(), &key, delivery).await {
        tracing::warn!(bot = %bot.id, %error, "插話的送達結果沒寫進帳，補記時會當成 unknown");
    }
    absorb(app, &bot.id, &key, queued, &current.id, delivery).await
}

/// 排著的這一則其實已經打進 pane（上次記帳之後沒能收尾）：只補記成補充，不重打。`true`＝處理掉了。
pub(super) async fn recover<C: QueueContext>(app: &C, bot_id: &str, queued: &db::Turn) -> anyhow::Result<bool> {
    let Some(request_id) = queued.client_request_id.as_deref() else { return Ok(false) };
    let key = (bot_id.to_string(), request_id.to_string());
    let Some((turn_id, _, delivery, _)) = super::codex_steer::load(app.db(), &key).await? else { return Ok(false) };
    tracing::warn!(bot = %bot_id, turn = %queued.id, into = %turn_id, delivery, "這一則上次已經打進 agy，只補記成補充，不重送");
    absorb(app, bot_id, &key, queued, &turn_id, super::codex_steer::delivery_of(&delivery)).await?;
    Ok(true)
}

/// 把 `queued` 那筆回合的訊息搬進 `into`、記成補充，拿掉 queued 回合。同一個交易。
async fn absorb<C: QueueContext>(app: &C, bot_id: &str, key: &(String, String), queued: &db::Turn, into: &str, delivery: &str) -> anyhow::Result<()> {
    #[cfg(feature = "test-hooks")]
    super::race_point::hit("agy_insert_before_absorb", bot_id).await;
    let now = db::now();
    let mut tx = db::begin_write(app.db()).await?;
    let message_id: String = sqlx::query_scalar("SELECT id FROM messages WHERE turn_id = ? AND role = 'user' ORDER BY created_at, rowid LIMIT 1")
        .bind(&queued.id)
        .fetch_one(&mut *tx)
        .await?;
    sqlx::query("UPDATE messages SET sent_via = 'supplement', created_at = ? WHERE id = ?").bind(&now).bind(&message_id).execute(&mut *tx).await?;
    sqlx::query("UPDATE messages SET turn_id = ? WHERE turn_id = ?").bind(into).bind(&queued.id).execute(&mut *tx).await?;
    sqlx::query("UPDATE ledger_items SET source_turn_id = ? WHERE source_turn_id = ?").bind(into).bind(&queued.id).execute(&mut *tx).await?;
    sqlx::query("DELETE FROM agy_image_marks WHERE turn_id = ?").bind(&queued.id).execute(&mut *tx).await?;
    let note = match delivery {
        "unknown" => Some(insert_message_tx(&mut tx, &queued.conversation_id, Some(into), "system", UNKNOWN_NOTE, "system", false, None).await?),
        _ => None,
    };
    let gone = sqlx::query("DELETE FROM turns WHERE id = ? AND status = 'queued'").bind(&queued.id).execute(&mut *tx).await?;
    anyhow::ensure!(gone.rows_affected() == 1, "queued turn {} is no longer queued", queued.id);
    sqlx::query("UPDATE codex_steers SET message_id = ? WHERE bot_id = ? AND client_request_id = ?")
        .bind(&message_id)
        .bind(&key.0)
        .bind(&key.1)
        .execute(&mut *tx)
        .await?;
    let message: db::Message = sqlx::query_as("SELECT *, rowid AS seq FROM messages WHERE id = ?").bind(&message_id).fetch_one(&mut *tx).await?;
    tx.commit().await?;
    tracing::info!(bot = %bot_id, turn = %queued.id, into, delivery, "使用者的訊息插進等待背景工作的 agy 回合");
    app.message_added(bot_id, message).await;
    if let Some(note) = note {
        app.message_added(bot_id, note).await;
    }
    app.turn_changed(into).await;
    app.emit("resync", json!({"reason": "agy_inserted", "turn_id": queued.id})).await;
    Ok(())
}

/// 同一個 `client_request_id` 重送、那一則已經插進去了：回它所屬的回合，不再排一次。
pub(super) fn already_inserted<'a>(
    app: &'a impl crate::capabilities::Db,
    bot: &'a db::Bot,
    client_request_id: &'a str,
    text: &'a str,
    reply: Option<&'a am_base::reply_quote::ReplyQuote>,
) -> impl std::future::Future<Output = LcResult<Option<PromptOut>>> + 'a {
    Box::pin(async move {
        if bot.kind != "agy" {
            return Ok(None);
        }
        let key = (bot.id.clone(), client_request_id.to_string());
        let Some((turn_id, hash, delivery, Some(message_id))) = super::codex_steer::load(app.db(), &key).await.map_err(up)? else { return Ok(None) };
        if hash != super::codex_steer::text_hash(text, reply) {
            return Err(LcError::conflict("client_request_id already used with different text", json!({"reason": "text_mismatch", "turn_id": turn_id})));
        }
        Ok(Some(PromptOut { turn_id, message_id, delivery: super::codex_steer::delivery_of(&delivery).into(), send_now: Some("steered") }))
    })
}

/// PreInvocation 的 `lastUserInput` 就是證不出送達的那則補充：補上證據並在回合裡說一聲。回要推播的訊息。
pub async fn confirm_by_input(pool: &sqlx::SqlitePool, bot_id: &str, run_id: &str, input: &str) -> anyhow::Result<Option<db::Message>> {
    let rows: Vec<(String, String, String, Option<String>, Option<String>)> = sqlx::query_as(
        "SELECT s.client_request_id, t.id, m.content, m.attachments_json, m.reply_quote_json FROM codex_steers s
           JOIN turns t ON t.id = s.turn_id JOIN messages m ON m.id = s.message_id
          WHERE s.bot_id = ? AND t.run_id = ? AND t.status = 'in_flight' AND s.delivery NOT IN ('ok','unverified')",
    )
    .bind(bot_id)
    .bind(run_id)
    .fetch_all(pool)
    .await?;
    let same = |a: &str, b: &str| a.trim().replace("\r\n", "\n") == b.trim().replace("\r\n", "\n");
    let mut matched = rows.into_iter().filter(|(_, _, content, files, reply)| crate::attach::delivered_texts(content, files.as_deref(), reply.as_deref()).iter().any(|t| same(t, input)));
    let (Some((request_id, turn_id, ..)), None) = (matched.next(), matched.next()) else {
        return Ok(None);
    };
    let mut tx = db::begin_write(pool).await?;
    let changed = sqlx::query("UPDATE codex_steers SET delivery = 'ok' WHERE bot_id = ? AND client_request_id = ? AND delivery NOT IN ('ok','unverified')")
        .bind(bot_id)
        .bind(&request_id)
        .execute(&mut *tx)
        .await?;
    if changed.rows_affected() == 0 {
        return Ok(None);
    }
    let conv: String = sqlx::query_scalar("SELECT conversation_id FROM turns WHERE id = ?").bind(&turn_id).fetch_one(&mut *tx).await?;
    let note = insert_message_tx(&mut tx, &conv, Some(&turn_id), "system", CONFIRMED_NOTE, "system", false, None).await?;
    tx.commit().await?;
    Ok(Some(note))
}
