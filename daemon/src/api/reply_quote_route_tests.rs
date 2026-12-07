//! `POST /api/bots/{id}/prompt` 的 `reply_quote`（#2317）：權限、所屬對話、長度與 `/` 指令的拒絕，以及送出後的組字與存檔。
use super::*;

async fn bot_with_message(e: &crate::testing::Env, name: &str, running: bool, role: &str, content: &str) -> (String, String) {
    let bot = crate::testing::claude_bot(&e.app, &e.project_id, name).await;
    if running {
        sqlx::query("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, pane_typed, started_at) VALUES (?,?,'running','working','ws-1',?,?,'test',1,?)")
            .bind(db::ulid())
            .bind(&bot.id)
            .bind(format!("pane-{name}"))
            .bind(name)
            .bind(db::now())
            .execute(&e.app.db)
            .await
            .unwrap();
    }
    let conv = db::conversation_id(&e.app.db, &bot.id).await.unwrap();
    let message = db::ulid();
    sqlx::query("INSERT INTO messages (id, conversation_id, role, content, source, incomplete, created_at) VALUES (?,?,?,?,'web',0,?)")
        .bind(&message)
        .bind(&conv)
        .bind(role)
        .bind(content)
        .bind(db::now())
        .execute(&e.app.db)
        .await
        .unwrap();
    (bot.id, message)
}

async fn send_with_quote(e: &crate::testing::Env, bot: &str, principal: RequestPrincipal, text: &str, crid: &str, reply: Value) -> (StatusCode, Value) {
    let body: PromptIn = serde_json::from_value(json!({"text": text, "client_request_id": crid, "queue_if_busy": true, "reply_quote": reply})).unwrap();
    let resp = match prompt_bot(State(e.app.clone()), Path(bot.to_string()), HeaderMap::new(), Extension(principal), Json(body)).await {
        Ok(r) => r,
        Err(err) => err.into_response(),
    };
    let status = resp.status();
    let bytes = axum::body::to_bytes(resp.into_body(), 1 << 20).await.unwrap();
    (status, serde_json::from_slice(&bytes).unwrap_or(Value::Null))
}

#[tokio::test]
async fn a_user_reply_quote_is_composed_for_the_agent_and_stored_on_the_message() {
    let e = crate::testing::env().await;
    let (bot, target) = bot_with_message(&e, "quote-ok", true, "assistant", "先把 API 拆開\n第二行").await;
    let (status, body) = send_with_quote(&e, &bot, RequestPrincipal::User, "好，照這樣改", "reply-ok", json!({"message_id": target, "quote": "先把 API 拆開\n第二行"})).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let (content, stored): (String, Option<String>) = sqlx::query_as("SELECT content, reply_quote_json FROM messages WHERE role = 'user' AND turn_id = ?")
        .bind(body["turn_id"].as_str().unwrap())
        .fetch_one(&e.app.db)
        .await
        .unwrap();
    assert_eq!(content, "好，照這樣改", "對話裡存的是使用者打的字");
    let quote = am_base::reply_quote::parse(stored.as_deref()).expect("reply_quote_json");
    assert_eq!((quote.who.as_str(), quote.quote.as_str()), ("assistant", "先把 API 拆開\n第二行"));
    let prompt_text: String = sqlx::query_scalar("SELECT prompt_text FROM turns WHERE id = ?").bind(body["turn_id"].as_str().unwrap()).fetch_one(&e.app.db).await.unwrap();
    assert!(prompt_text.starts_with("Re your "), "送給 agent 的字要帶前綴：{prompt_text}");
    assert!(prompt_text.ends_with("\n\n好，照這樣改"), "{prompt_text}");
}

#[tokio::test]
async fn a_bot_cannot_send_a_reply_quote() {
    let e = crate::testing::env().await;
    let (bot, target) = bot_with_message(&e, "quote-permission", false, "user", "原話").await;
    let (status, body) = send_with_quote(&e, &bot, RequestPrincipal::Bot(bot.clone()), "回覆", "reply-bot", json!({"message_id": target, "quote": "原話"})).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert_eq!(body["reason"], "reply_quote_user_only");
}

#[tokio::test]
async fn a_quote_must_point_into_this_bots_conversation() {
    let e = crate::testing::env().await;
    let (bot, _) = bot_with_message(&e, "quote-scope-a", false, "user", "這個 bot 的").await;
    let (_, other) = bot_with_message(&e, "quote-scope-b", false, "assistant", "別的 bot 的").await;
    let (status, body) = send_with_quote(&e, &bot, RequestPrincipal::User, "回覆", "reply-foreign", json!({"message_id": other, "quote": "別的 bot 的"})).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert_eq!(body["reason"], "reply_target_not_found");
}

#[tokio::test]
async fn system_messages_and_bad_lengths_and_slash_commands_are_refused() {
    let e = crate::testing::env().await;
    let (bot, system) = bot_with_message(&e, "quote-limits", false, "system", "系統訊息").await;
    let (_, user) = bot_with_message(&e, "quote-limits-user", false, "user", "一般").await;
    let (status, body) = send_with_quote(&e, &bot, RequestPrincipal::User, "回覆", "reply-system", json!({"message_id": system, "quote": "系統訊息"})).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert_eq!(body["reason"], "reply_target_not_quotable");
    let too_long = "字".repeat(am_base::reply_quote::MAX_QUOTE_CHARS + 1);
    let (status, body) = send_with_quote(&e, &bot, RequestPrincipal::User, "回覆", "reply-long", json!({"message_id": user, "quote": too_long})).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert_eq!(body["reason"], "reply_quote_too_long");
    let (status, body) = send_with_quote(&e, &bot, RequestPrincipal::User, "/compact", "reply-slash", json!({"message_id": user, "quote": "一般"})).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert_eq!(body["reason"], "reply_quote_with_command");
}
