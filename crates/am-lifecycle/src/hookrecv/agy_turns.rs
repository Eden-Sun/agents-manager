//! agy 的 Stop 屬於哪一回合，以及回合進行中的回覆怎麼留（#2266，SPEC §12a.14）。
//!
//! 背景工作還在時主對話每講完一段就一則 `fullyIdle:false` 的 Stop（計時器續答、cron、使用者插話後的回覆），最後才是 `fullyIdle:true`。
//! 每一段都留在同一回合；Stop 遲到、而回合已經換成下一則時，歸回原回合，不碰新的那一則。

use super::*;

fn input(payload: &Value) -> Option<&str> {
    ["lastUserMessage", "last_user_message", "lastUserInput", "last_user_input"]
        .iter()
        .find_map(|k| payload.get(*k).and_then(Value::as_str).map(str::trim).filter(|v| !v.is_empty()))
}

fn at(raw: Option<&str>) -> Option<chrono::DateTime<chrono::FixedOffset>> {
    chrono::DateTime::parse_from_rfc3339(raw?).ok()
}

async fn sent_texts(app: &impl crate::capabilities::Db, turn: &db::Turn) -> Result<Option<Vec<String>>> {
    with_supplements(app, &turn.id, turn_prompt(app, turn).await?.as_deref()).await
}

/// 這則 Stop 回答的不是 `current`，而是同一個 run 更早的哪一回合；`None`＝照既有規則（歸現在這一回合）。
///
/// 輸入對不上現在這一則、對得上更早的＝更早的。兩邊都對得上（連送相同文字）就看時間：Stop 在現在這一則送出之前就觸發的是更早那一則。
/// 沒有 in-flight 時只往備援收掉的回合找（真的完成過的回合不重開）。
pub(super) async fn older_owner(app: &impl crate::capabilities::Db, run: &db::Run, body: &HookBody) -> Result<Option<db::Turn>> {
    let Some(seen) = input(&body.payload) else { return Ok(None) };
    let current = db::in_flight_turn(app.db(), &run.id).await?;
    let same_text = match &current {
        Some(t) => !answers_none_of(sent_texts(app, t).await?.as_deref(), Some(seen)),
        None => false,
    };
    if same_text {
        let sent = current.as_ref().and_then(|t| at(t.delivered_at.as_deref().or(Some(&t.created_at))));
        let before = matches!((at(body.received_at.as_deref()), sent), (Some(fired), Some(sent)) if fired + RESEND_CLOCK_SKEW < sent);
        if !before {
            return Ok(None);
        }
    }
    let older: Vec<db::Turn> = sqlx::query_as(
        "SELECT * FROM turns WHERE run_id = ? AND id <> ? AND origin <> 'external'
            AND (status = 'completed_fallback' OR (status = 'completed' AND ?))
          ORDER BY created_at DESC, rowid DESC LIMIT 5",
    )
    .bind(&run.id)
    .bind(current.as_ref().map_or("", |t| t.id.as_str()))
    .bind(current.is_some())
    .fetch_all(app.db())
    .await?;
    for turn in older {
        if let Some(texts) = sent_texts(app, &turn).await? {
            if !answers_none_of(Some(&texts), Some(seen)) {
                return Ok(Some(turn));
            }
        }
    }
    Ok(None)
}

/// `turn` 最後一則對話訊息就是這段回覆（之後沒有新的使用者訊息）。
async fn already_last(conn: &mut sqlx::SqliteConnection, turn_id: &str, text: &str) -> Result<bool> {
    let last: Option<(String, String)> = sqlx::query_as(
        "SELECT role, content FROM messages WHERE turn_id = ? AND role IN ('user','assistant') ORDER BY created_at DESC, rowid DESC LIMIT 1",
    )
    .bind(turn_id)
    .fetch_optional(&mut *conn)
    .await?;
    Ok(last.is_some_and(|(role, content)| role == "assistant" && content.trim() == text.trim()))
}

/// 最後一則 Stop 重複了已經留下的那一段（背景工作完成、agy 沒有再講話）：不再存一則。
pub(super) async fn repeats_last_reply(conn: &mut sqlx::SqliteConnection, provider: &str, turn_id: &str, text: &str) -> Result<bool> {
    Ok(provider == "agy" && already_last(conn, turn_id, text).await?)
}

/// 把一段回覆加進 `turn`；跟最後一段一樣就不加。訊息 id 用收件匣事件的 id，同一則事件重播不會多一則。
pub(super) async fn append_reply_tx(conn: &mut sqlx::SqliteConnection, turn: &db::Turn, text: &str, event_id: Option<&str>) -> Result<Option<db::Message>> {
    if text.trim().is_empty() || already_last(conn, &turn.id, text).await? {
        return Ok(None);
    }
    let id = event_id.map(str::to_string).unwrap_or_else(db::ulid);
    let added = sqlx::query(
        "INSERT OR IGNORE INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at) VALUES (?,?,?,'assistant',?,'hook',0,?)",
    )
    .bind(&id)
    .bind(&turn.conversation_id)
    .bind(&turn.id)
    .bind(text)
    .bind(db::now())
    .execute(&mut *conn)
    .await?;
    if added.rows_affected() == 0 {
        return Ok(None);
    }
    Ok(Some(sqlx::query_as("SELECT *, rowid AS seq FROM messages WHERE id = ?").bind(&id).fetch_one(&mut *conn).await?))
}

async fn append_reply(app: &(impl crate::capabilities::Db + crate::events::ports::TurnCommands), bot_id: &str, turn: &db::Turn, text: &str, event_id: Option<&str>) -> Result<()> {
    let mut tx = db::begin_write(app.db()).await?;
    let added = append_reply_tx(&mut tx, turn, text, event_id).await?;
    tx.commit().await?;
    if let Some(message) = added {
        app.emit_message_added(bot_id, message).await;
        app.emit_turn(&turn.id).await;
    }
    Ok(())
}

/// 遲到的 `fullyIdle:true` Stop 歸回更早的 `turn`：備援收掉的補成完成，已經完成的只補上還沒有的那一段。
pub(super) async fn settle_older(
    app: &(impl crate::capabilities::Db + crate::events::ports::TurnCommands),
    bot_id: &str,
    turn: &db::Turn,
    text: &str,
    session_id: &Option<String>,
    event_id: Option<&str>,
) -> Result<()> {
    tracing::info!(turn = %turn.id, bot = %bot_id, "agy 遲到的 Stop 歸回原本那一回合，不碰現在這一則");
    if turn.status == "completed_fallback" {
        return fill_or_drop_late_hook(app, turn, text, session_id, &None, true, event_id).await;
    }
    append_reply(app, bot_id, turn, text, event_id).await
}

/// 主對話 `fullyIdle:false` 的 Stop：記下「還沒完全閒置」，回覆留在它所屬的回合，不收尾。
pub(super) async fn not_idle<H: HookHost>(app: &H, bot: &db::Bot, run: &db::Run, body: &HookBody, event_id: Option<&str>) -> Result<()> {
    let text = ["lastAssistantMessage", "last_assistant_message"].iter().find_map(|k| body.payload.get(*k).and_then(Value::as_str)).unwrap_or_default();
    if let Some(older) = older_owner(app, run, body).await? {
        return append_reply(app, &bot.id, &older, text, event_id).await;
    }
    let Some(turn) = db::in_flight_turn(app.db(), &run.id).await? else { return Ok(()) };
    lifecycle::agy_busy::record_not_idle(app.db(), run, &turn.id, at(body.received_at.as_deref()).map(|t| t.with_timezone(&chrono::Utc))).await?;
    if turn.delivery == "unknown" && answers_none_of(sent_texts(app, &turn).await?.as_deref(), input(&body.payload)) {
        return Ok(());
    }
    append_reply(app, &bot.id, &turn, text, event_id).await?;
    app.emit_bot_status(&bot.id).await;
    app.schedule_flush_queued(&bot.id);
    Ok(())
}

/// PreInvocation 帶的 `lastUserInput` 證明先前證不出送達的那則補充其實收到了。
pub(super) async fn confirm_supplement<H: HookHost>(app: &H, bot: &db::Bot, run: &db::Run, body: &HookBody) -> Result<()> {
    let pre = ["hookEventName", "hook_event_name"].iter().find_map(|k| body.payload.get(*k).and_then(Value::as_str));
    if body.truncated || !pre.is_some_and(|e| e.eq_ignore_ascii_case("preinvocation")) {
        return Ok(());
    }
    let Some(seen) = input(&body.payload) else { return Ok(()) };
    if let Some(note) = lifecycle::agy_insert::confirm_by_input(app.db(), &bot.id, &run.id, seen).await? {
        app.emit_message_added(&bot.id, note).await;
    }
    Ok(())
}
