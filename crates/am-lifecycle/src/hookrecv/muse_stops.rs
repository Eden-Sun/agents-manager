use super::*;

pub(super) async fn submitted_prompts(
    app: &impl crate::capabilities::Db,
    body: &HookBody,
    session: Option<&str>,
    prompt_id: Option<&str>,
) -> Result<Vec<String>> {
    let (Some(session), Some(prompt_id)) = (session.filter(|s| !s.is_empty()), prompt_id.filter(|s| !s.is_empty())) else {
        return Ok(Vec::new());
    };
    let prompts: Vec<String> = sqlx::query_scalar(
        "SELECT json_extract(body_json, '$.payload.prompt') FROM hook_events
          WHERE bot_id=? AND provider='muse'
            AND json_extract(body_json, '$.payload.hook_event_name')='UserPromptSubmit'
            AND json_extract(body_json, '$.payload.session_id')=?
            AND COALESCE(json_extract(body_json, '$.payload.prompt_id'), json_extract(body_json, '$.payload.turn_id'))=?
            AND json_type(body_json, '$.payload.prompt')='text'
            AND COALESCE(json_extract(body_json, '$.payload.agent_id'), '')=''
            AND COALESCE(json_extract(body_json, '$.payload.agent_type'), '')=''
          ORDER BY rowid",
    )
    .bind(&body.bot_id)
    .bind(session)
    .bind(prompt_id)
    .fetch_all(app.db())
    .await?;
    Ok(prompts.into_iter().filter(|s| !s.trim().is_empty()).collect())
}

pub(super) async fn predates_delivery(app: &impl crate::capabilities::Db, body: &HookBody, turn: &db::Turn) -> Result<bool> {
    let received = body.received_at.as_deref().and_then(db::parse_ts);
    let delivered = turn.delivered_at.as_deref().and_then(db::parse_ts);
    match (received, delivered) {
        (Some(received), Some(delivered)) if received < delivered => {
            Ok(db::bot_host(app.db(), &body.bot_id).await? == crate::config::LOCAL_HOST)
        }
        _ => Ok(false),
    }
}

pub(super) async fn revise_reply(
    app: &impl HookHost,
    bot: &str,
    turn: &str,
    reply: &str,
    event_id: Option<&str>,
    received_at: Option<&str>,
) -> Result<Option<String>> {
    if reply.trim().is_empty() {
        return Ok(None);
    }

    let mut tx = db::begin_write(app.db()).await?;
    let original: Option<(String, Option<String>)> = sqlx::query_as(
        "SELECT conversation_id, run_id FROM turns WHERE id=? AND status='completed'",
    )
    .bind(turn)
    .fetch_optional(&mut *tx)
    .await?;
    let Some((conv, run)) = original else { return Ok(None) };
    let link = format!("{}{turn}:", crate::muse_hook::STOP_FOLLOWUP_PREFIX);
    let (latest, message_id, content, previous_at): (String, Option<String>, Option<String>, Option<String>) = sqlx::query_as(
        "SELECT t.id,m.id,m.content,COALESCE(json_extract(e.body_json,'$.received_at'),json_extract(o.body_json,'$.received_at'))
          FROM turns t LEFT JOIN hook_events e ON e.id=t.source_event_id
          LEFT JOIN hook_events o ON o.id=(SELECT source_event_id FROM turns WHERE id=?)
          LEFT JOIN messages m ON m.id=(SELECT id FROM messages
            WHERE turn_id=t.id AND role='assistant' AND source='hook' AND rewound_at IS NULL
            ORDER BY created_at DESC,rowid DESC LIMIT 1)
          WHERE t.conversation_id=? AND (t.id=? OR (t.origin='external' AND t.client_request_id GLOB ?))
          ORDER BY t.rowid DESC LIMIT 1",
    )
    .bind(turn)
    .bind(&conv)
    .bind(turn)
    .bind(format!("{link}*"))
    .fetch_one(&mut *tx)
    .await?;
    let incoming = received_at.and_then(db::parse_ts);
    let previous = previous_at.as_deref().and_then(db::parse_ts);
    if incoming.as_ref().zip(previous.as_ref()).is_some_and(|(at, previous)| at < previous) {
        return Ok(None);
    }
    if content.as_deref() == Some(reply) {
        if let Some(event) = event_id.filter(|_| incoming.is_some()) {
            sqlx::query("UPDATE turns SET source_event_id=? WHERE id=?")
                .bind(event).bind(&latest).execute(&mut *tx).await?;
            tx.commit().await?;
        }
        return Ok(None);
    }

    let notice_recorded: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM relay_requests r WHERE r.to_turn_id=? AND
           (r.notified_at IS NOT NULL OR EXISTS(
             SELECT 1 FROM turns n JOIN conversations c ON c.id=n.conversation_id
              WHERE c.bot_id=r.from_bot_id AND n.client_request_id='relay-result:' || r.id || ':r' || r.attempts
                AND n.delivery<>'failed'
           )))",
    )
    .bind(turn)
    .fetch_one(&mut *tx)
    .await?;
    let create_correction = if notice_recorded || latest != turn {
        let mixed: bool = sqlx::query_scalar(crate::db::predicates::MIXED_TURN_INPUT_SQL)
            .bind(turn)
            .fetch_one(&mut *tx)
            .await?;
        if mixed && latest != turn {
            return Ok(None);
        }
        !mixed
    } else {
        false
    };
    let (turn, message) = if create_correction {
        let followup = db::ulid();
        let now = db::now();
        sqlx::query(
            "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, created_at, completed_at, source_event_id)
             VALUES (?,?,?,'external','completed','ok',?,?,?,?)",
        )
        .bind(&followup)
        .bind(&conv)
        .bind(&run)
        .bind(format!("{link}{followup}"))
        .bind(&now)
        .bind(&now)
        .bind(event_id)
        .execute(&mut *tx)
        .await?;
        let message = tx.insert_message_tx(&conv, Some(&followup), "assistant", reply, "hook", false, None).await?;
        (followup, message)
    } else {
        sqlx::query("UPDATE turns SET source_event_id=COALESCE(?,source_event_id) WHERE id=?")
            .bind(event_id)
            .bind(turn)
            .execute(&mut *tx)
            .await?;
        let id = match message_id {
            Some(id) => id,
            None => tx.insert_message_tx(&conv, Some(turn), "assistant", reply, "hook", false, None).await?.id,
        };
        sqlx::query("UPDATE messages SET content=?, updated_at=? WHERE id=?")
            .bind(reply).bind(db::now()).bind(&id).execute(&mut *tx).await?;
        let message = sqlx::query_as("SELECT *, rowid AS seq FROM messages WHERE id=?").bind(&id).fetch_one(&mut *tx).await?;
        (turn.to_string(), message)
    };
    tx.commit().await?;
    app.emit_message_added(bot, message).await;
    app.emit_turn(&turn).await;
    Ok(Some(turn))
}
