//! `POST /api/bots/{id}/prompt` 的 `reply_quote`（#2317 引用回覆）：驗證、補上被引用那則的角色與時間。

use crate::lifecycle::LcError;
use crate::state::App;
use am_base::reply_quote::{self, ReplyQuote, ReplyQuoteIn};
use chrono::{DateTime, Utc};
use serde_json::json;

fn refuse(reason: &str) -> LcError {
    LcError::BadValue(json!({"error": "bad_request", "reason": reason, "sent": false}))
}

pub(crate) async fn resolve(
    app: &App,
    bot_id: &str,
    user_principal: bool,
    input: Option<&ReplyQuoteIn>,
    text: &str,
    submit_draft: bool,
) -> Result<Option<ReplyQuote>, LcError> {
    let Some(input) = input else { return Ok(None) };
    if !user_principal {
        return Err(refuse("reply_quote_user_only"));
    }
    if submit_draft {
        return Err(refuse("reply_quote_with_submit_draft"));
    }
    if text.trim_start().starts_with('/') {
        return Err(refuse("reply_quote_with_command"));
    }
    let quote = reply_quote::clean_quote(&input.quote).map_err(refuse)?;
    let row: Option<(String, String, String)> = sqlx::query_as(
        "SELECT m.role, m.content, m.created_at FROM messages m JOIN conversations c ON c.id = m.conversation_id
          WHERE m.id = ? AND c.bot_id = ? AND m.rewound_at IS NULL AND m.incomplete = 0",
    )
    .bind(&input.message_id)
    .bind(bot_id)
    .fetch_optional(&app.db)
    .await
    .map_err(|e| LcError::Upstream(e.to_string()))?;
    let Some((role, content, created_at)) = row else { return Err(refuse("reply_target_not_found")) };
    let Some(who) = reply_quote::who_for_role(&role) else { return Err(refuse("reply_target_not_quotable")) };
    if content.trim().is_empty() {
        return Err(refuse("reply_target_not_quotable"));
    }
    let at: DateTime<Utc> = created_at.parse().map_err(|_| refuse("reply_target_not_quotable"))?;
    let tz_name = app.cfg.agents_fresh().await.time_zone().to_string();
    let tz: chrono_tz::Tz = tz_name.parse().unwrap_or(chrono_tz::Asia::Taipei);
    Ok(Some(ReplyQuote {
        message_id: input.message_id.clone(),
        who: who.to_string(),
        when: reply_quote::when_label(at, Utc::now(), tz),
        quote,
    }))
}
