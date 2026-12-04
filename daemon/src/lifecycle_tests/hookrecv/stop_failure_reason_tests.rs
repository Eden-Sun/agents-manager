use super::api_error_stop_failure_tests::{delivered, nudge_crids, turn_status};
use super::*;
use crate::lifecycle::api_error_nudge;
use crate::testing as tt;
use std::time::Duration;

fn failed(v: &Value) -> (FailureReason, Option<String>, Option<String>) {
    match classify("claude", v) {
        HookKind::TurnFailed { reason, detail, quota_line, .. } => (reason, detail, quota_line),
        other => panic!("expected TurnFailed, got {other:?}"),
    }
}

fn payload(extra: Value) -> Value {
    let mut v = json!({"hook_event_name": "StopFailure", "session_id": "s1", "prompt_id": "p1"});
    v.as_object_mut().unwrap().extend(extra.as_object().unwrap().clone());
    v
}

/// 官方文件的 `error` 列舉：分類只看列舉，給人看的原因取 `last_assistant_message`。
#[test]
fn the_documented_error_values_map_to_their_reasons() {
    let cases = [
        ("authentication_failed", FailureReason::Auth),
        ("oauth_org_not_allowed", FailureReason::Auth),
        ("cloud_credential_error", FailureReason::Auth),
        ("account_on_hold", FailureReason::Permanent),
        ("billing_error", FailureReason::Permanent),
        ("invalid_request", FailureReason::Permanent),
        ("model_not_found", FailureReason::Permanent),
        ("rate_limit", FailureReason::RateLimit),
        ("server_error", FailureReason::Api),
        ("max_output_tokens", FailureReason::Api),
        ("unknown", FailureReason::Api),
    ];
    for (error, want) in cases {
        let v = payload(json!({"error": error, "last_assistant_message": "API Error: something happened"}));
        let (reason, detail, _) = failed(&v);
        assert_eq!(reason, want, "{error}");
        assert_eq!(detail.as_deref(), Some("API Error: something happened"), "{error}");
    }
}

/// 列舉分得出來就不看文字：錯誤句裡剛好有 cancel／abort 字樣，也不能被當成使用者中斷。
#[test]
fn an_error_sentence_with_cancel_or_abort_is_not_a_user_interrupt() {
    let v = payload(json!({"error": "server_error", "last_assistant_message": "API Error: request was cancelled upstream, abort"}));
    let (reason, _, _) = failed(&v);
    assert_eq!(reason, FailureReason::Api);
}

/// `last_assistant_message` 在 `Stop` 裡是正常回覆：不像錯誤句的（多行、太長、沒有錯誤字樣）不當原因。
#[test]
fn a_normal_reply_in_last_assistant_message_is_not_shown_as_the_error() {
    let reply = "好的，我已經把測試改完了。\n\n接下來要跑整包檢查。";
    let v = payload(json!({"error": "server_error", "last_assistant_message": reply, "error_details": "Internal error 500"}));
    assert_eq!(failed(&v).1.as_deref(), Some("Internal error 500"));

    let long = format!("API Error: {}", "x".repeat(400));
    let v = payload(json!({"error": "server_error", "last_assistant_message": long}));
    assert_eq!(failed(&v).1.as_deref(), Some("server_error"), "太長的不採用，退回舊的文字撈取");

    let v = payload(json!({"error": "server_error", "last_assistant_message": "這是上一段正常回覆，沒有原因的字眼"}));
    assert_eq!(failed(&v).1.as_deref(), Some("server_error"));
}

#[test]
fn the_shown_reason_masks_url_queries_and_is_capped() {
    let v = payload(json!({"error": "server_error", "error_details": "Get https://api.example.com/v1/x?token=SECRET123&a=b failed"}));
    let shown = failed(&v).1.unwrap();
    assert_eq!(shown, "Get https://api.example.com/v1/x?… failed");
    assert!(!shown.contains("SECRET123"));

    let v = payload(json!({"error": "server_error", "error_details": "x".repeat(1000)}));
    let shown = failed(&v).1.unwrap();
    assert_eq!(shown.chars().count(), 301, "300 字加一個省略號");
    assert!(shown.ends_with('…'));
}

/// 短暫的 429 不是撞限：只有文字明確是額度用完才留下撞限原文。
#[test]
fn a_transient_429_is_not_a_limit_hit_but_an_exhausted_quota_is() {
    let v = payload(json!({"error": "rate_limit", "last_assistant_message": "API Error: 429 Too Many Requests"}));
    let (reason, _, quota) = failed(&v);
    assert_eq!(reason, FailureReason::RateLimit);
    assert_eq!(quota, None);

    let v = payload(json!({"error": "rate_limit", "last_assistant_message": "You've hit your usage limit · resets 5pm"}));
    let (_, _, quota) = failed(&v);
    assert_eq!(quota.as_deref(), Some("You've hit your usage limit · resets 5pm"));
}

/// 舊 payload（只有 `reason`／`error` 字串，沒有 `last_assistant_message`）的分類與原因照舊。
#[test]
fn an_old_payload_classifies_and_shows_exactly_as_before() {
    let v = json!({"hook_event_name": "StopFailure", "session_id": "s1", "prompt_id": "p1", "reason": "429 rate_limit"});
    let (reason, detail, quota) = failed(&v);
    assert_eq!((reason, detail.as_deref(), quota), (FailureReason::RateLimit, Some("429 rate_limit"), None));

    let v = json!({"hook_event_name": "StopFailure", "session_id": "s1", "prompt_id": "p1", "reason": "You've hit your usage limit · resets 5pm"});
    assert!(failed(&v).2.is_some(), "舊的撞限橫幅仍記成撞限");

    let v = json!({"hook_event_name": "StopFailure", "session_id": "s1", "prompt_id": "p1", "error": {"type": "overloaded_error"}});
    let (reason, detail, _) = failed(&v);
    assert_eq!((reason, detail.as_deref()), (FailureReason::RateLimit, Some("overloaded_error")));

    let v = json!({"hook_event_name": "StopFailure", "session_id": "s1", "prompt_id": "p1", "reason": "Interrupted by user"});
    assert_eq!(failed(&v).0, FailureReason::Interrupted);

    let v = json!({"hook_event_name": "StopFailure", "session_id": "s1", "prompt_id": "p1"});
    assert_eq!(failed(&v), (FailureReason::Unknown, None, None));
}

/// 帳號停權、帳單、請求格式與模型不存在：收回合、寫原因，但不進自動續行，也不記成撞限。
#[tokio::test]
async fn a_permanent_failure_is_recorded_but_never_auto_continued() {
    let env = tt::env().await;
    let app = env.app.clone();
    for error in ["account_on_hold", "billing_error", "invalid_request", "model_not_found"] {
        let (bot_id, _run_id, turn_id, _pane) = delivered(&app, &env.project_id).await;
        let body = HookBody {
            bot_id: bot_id.clone(),
            provider: "claude".into(),
            payload: payload(json!({"prompt_id": format!("p-{bot_id}"), "error": error,
                                    "last_assistant_message": "API Error: 403 account on hold"})),
            received_at: None,
            truncated: false,
            run_id: None,
        };
        process(&app, &body).await.unwrap();
        assert_eq!(turn_status(&app, &turn_id).await, "failed", "{error}");
        assert!(api_error_nudge::pending_capture(&bot_id).is_none(), "{error} 不排畫面補讀");
        assert!(nudge_crids(&app, &bot_id).await.is_empty(), "{error} 不補續行");
        let conv = db::conversation_id(&app.db, &bot_id).await.unwrap();
        let note: String = sqlx::query_scalar("SELECT content FROM messages WHERE conversation_id=? AND role='system'")
            .bind(&conv)
            .fetch_one(&app.db)
            .await
            .unwrap();
        assert!(note.contains("不會自動重試的錯誤") && note.contains("API Error: 403 account on hold"), "{note}");
    }
}

/// 撞額度（文字明確）才標撞限；短暫 429 只收回合、不標。
#[tokio::test]
async fn only_an_exhausted_quota_marks_the_claude_account_as_limit_hit() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, _run, turn_id, _pane) = delivered(&app, &env.project_id).await;
    let transient = HookBody {
        bot_id: bot_id.clone(),
        provider: "claude".into(),
        payload: payload(json!({"prompt_id": format!("p-{bot_id}"), "error": "rate_limit",
                                "last_assistant_message": "API Error: 429 Too Many Requests"})),
        received_at: None,
        truncated: false,
        run_id: None,
    };
    process(&app, &transient).await.unwrap();
    assert_eq!(turn_status(&app, &turn_id).await, "failed");
    assert!(app.quotas.lock().await.values().all(|q| q.limit_hit.is_none()), "短暫 429 不標撞限");

    let (bot_id, _run, turn_id, _pane) = delivered(&app, &env.project_id).await;
    let exhausted = HookBody {
        bot_id: bot_id.clone(),
        provider: "claude".into(),
        payload: payload(json!({"prompt_id": format!("p-{bot_id}"), "error": "rate_limit",
                                "last_assistant_message": "You've hit your usage limit · resets 5pm"})),
        received_at: None,
        truncated: false,
        run_id: None,
    };
    process(&app, &exhausted).await.unwrap();
    assert_eq!(turn_status(&app, &turn_id).await, "failed");
    assert!(app.quotas.lock().await.values().any(|q| q.limit_hit.is_some()), "額度用完要標撞限");
}
