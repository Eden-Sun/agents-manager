use super::interrupt_hook_tests::{idle_run, in_flight, status, turn_count};
use super::*;
use crate::testing as tt;
use chrono::Duration as ChronoDuration;

const SESSION: &str = "sess-1";

fn ago(ms: i64) -> String {
    db::iso_at(chrono::Utc::now() - ChronoDuration::milliseconds(ms))
}

async fn store(app: &Arc<App>, body: &HookBody) -> String {
    let id = db::ulid();
    sqlx::query(
        "INSERT INTO hook_events (id, bot_id, provider, source, dedupe_key, body_json, received_at, attempts)
         VALUES (?,?,'claude','http',NULL,?,?,0)",
    )
    .bind(&id)
    .bind(&body.bot_id)
    .bind(serde_json::to_string(body).unwrap())
    .bind(body.received_at.clone().unwrap_or_else(db::now))
    .execute(&app.db)
    .await
    .unwrap();
    id
}

async fn submit(app: &Arc<App>, bot_id: &str, prompt_id: &str, received: &str) -> String {
    let body = HookBody {
        bot_id: bot_id.to_string(),
        provider: "claude".into(),
        payload: json!({"hook_event_name": "UserPromptSubmit", "session_id": SESSION, "prompt_id": prompt_id, "prompt": "請跑測試"}),
        received_at: Some(received.to_string()),
        truncated: false,
        run_id: None,
    };
    let event = store(app, &body).await;
    crate::hookrecv::process_for(app, &body, Some(&event)).await.unwrap();
    event
}

async fn resubmit(app: &Arc<App>, bot_id: &str, prompt_id: &str, received: &str, event: &str) {
    let body = HookBody {
        bot_id: bot_id.to_string(),
        provider: "claude".into(),
        payload: json!({"hook_event_name": "UserPromptSubmit", "session_id": SESSION, "prompt_id": prompt_id, "prompt": "請跑測試"}),
        received_at: Some(received.to_string()),
        truncated: false,
        run_id: None,
    };
    crate::hookrecv::process_for(app, &body, Some(event)).await.unwrap();
}

async fn finish(app: &Arc<App>, bot_id: &str, hook: &str, prompt_id: &str, reply: &str) {
    let body = HookBody {
        bot_id: bot_id.to_string(),
        provider: "claude".into(),
        payload: json!({"hook_event_name": hook, "session_id": SESSION, "prompt_id": prompt_id, "stop_hook_active": false, "last_assistant_message": reply, "error": "rate_limit"}),
        received_at: Some(db::now()),
        truncated: false,
        run_id: None,
    };
    let event = store(app, &body).await;
    crate::hookrecv::process_for(app, &body, Some(&event)).await.unwrap();
}

async fn completed_at(app: &Arc<App>, turn: &str) -> String {
    sqlx::query_scalar("SELECT completed_at FROM turns WHERE id=?").bind(turn).fetch_one(&app.db).await.unwrap()
}

async fn make_fallback(app: &Arc<App>, turn: &str) {
    sqlx::query("UPDATE turns SET status='completed_fallback', completed_at=? WHERE id=?")
        .bind(db::now())
        .bind(turn)
        .execute(&app.db)
        .await
        .unwrap();
}

async fn assistant_texts(app: &Arc<App>, turn: &str) -> Vec<String> {
    sqlx::query_scalar("SELECT content FROM messages WHERE turn_id=? AND role='assistant' ORDER BY created_at")
        .bind(turn)
        .fetch_all(&app.db)
        .await
        .unwrap()
}

async fn user_texts(app: &Arc<App>, turn: &str) -> Vec<String> {
    sqlx::query_scalar("SELECT content FROM messages WHERE turn_id=? AND role='user' ORDER BY created_at")
        .bind(turn)
        .fetch_all(&app.db)
        .await
        .unwrap()
}

#[tokio::test]
async fn a_submit_is_not_dropped_because_a_neighbour_with_another_prompt_completed_after_it_fired() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    submit(&app, &bot_id, "pa-1", &ago(3000)).await;
    let a = in_flight(&app, &run).await.expect("A 開出回合");
    assert!(in_flight(&app, &run).await.is_some(), "{a}");
    finish(&app, &bot_id, "Stop", "pa-1", "A reply").await;
    assert_eq!(turn_count(&app, &run).await, 1);

    submit(&app, &bot_id, "pb-1", &ago(10_000)).await;

    let b = in_flight(&app, &run).await.expect("B 的送出開出自己的回合，不因 A 比它晚收尾被丟掉");
    assert_eq!(user_texts(&app, &b).await, ["請跑測試"]);
    assert_eq!(turn_count(&app, &run).await, 2);
}

#[tokio::test]
async fn a_submit_whose_prompt_already_stopped_opens_nothing_and_a_replay_adds_nothing() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    let first = submit(&app, &bot_id, "p-same", &ago(3000)).await;
    finish(&app, &bot_id, "Stop", "p-same", "Done.").await;
    assert_eq!(turn_count(&app, &run).await, 1);

    resubmit(&app, &bot_id, "p-same", &ago(5000), &db::ulid()).await;
    resubmit(&app, &bot_id, "p-same", &ago(5000), &first).await;

    assert_eq!(turn_count(&app, &run).await, 1, "Stop 先到的同一個 prompt，遲到的送出不開新回合");
    assert!(in_flight(&app, &run).await.is_none());
}

#[tokio::test]
async fn a_fallback_neighbour_with_another_prompt_neither_drops_the_next_submit_nor_takes_its_reply() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    submit(&app, &bot_id, "pa-2", &ago(3000)).await;
    let a = in_flight(&app, &run).await.expect("A 開出回合");
    make_fallback(&app, &a).await;
    let done = completed_at(&app, &a).await;
    let before_a_closed = db::iso_at(chrono::DateTime::parse_from_rfc3339(&done).unwrap().with_timezone(&chrono::Utc) - ChronoDuration::milliseconds(400));

    submit(&app, &bot_id, "pb-2", &before_a_closed).await;

    let b = in_flight(&app, &run).await.expect("B 比 A 的備援收尾早送出，仍開出自己的回合");
    finish(&app, &bot_id, "Stop", "pb-2", "B reply").await;

    assert_eq!(status(&app, &b).await, "completed");
    assert_eq!(assistant_texts(&app, &b).await, ["B reply"]);
    assert_eq!(status(&app, &a).await, "completed_fallback", "A 的備援不被 B 的 Stop 認領");
    assert!(assistant_texts(&app, &a).await.is_empty(), "A 的回覆沒被覆寫");
    assert_eq!(turn_count(&app, &run).await, 2);
}

#[tokio::test]
async fn a_stop_for_a_prompt_that_has_no_turn_never_fills_a_fallback_turn_of_another_prompt() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    submit(&app, &bot_id, "pa-3", &ago(3000)).await;
    let a = in_flight(&app, &run).await.expect("A 開出回合");
    make_fallback(&app, &a).await;

    finish(&app, &bot_id, "Stop", "pb-3", "B reply").await;

    assert_eq!(status(&app, &a).await, "completed_fallback");
    assert!(assistant_texts(&app, &a).await.is_empty(), "另一個 prompt 的 Stop 不覆寫備援回合");
    assert_eq!(turn_count(&app, &run).await, 2, "改記成外部回合");
}

#[tokio::test]
async fn a_late_stop_of_the_fallback_turn_still_fills_it() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    submit(&app, &bot_id, "pa-4", &ago(3000)).await;
    let a = in_flight(&app, &run).await.expect("A 開出回合");
    make_fallback(&app, &a).await;

    finish(&app, &bot_id, "Stop", "pa-4", "A late reply").await;

    assert_eq!(status(&app, &a).await, "completed");
    assert_eq!(assistant_texts(&app, &a).await, ["A late reply"]);
    assert_eq!(turn_count(&app, &run).await, 1);
}

#[tokio::test]
async fn a_fallback_neighbour_with_another_prompt_does_not_fill_a_failed_submit_either() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    submit(&app, &bot_id, "pa-5", &ago(3000)).await;
    let a = in_flight(&app, &run).await.expect("A 開出回合");
    make_fallback(&app, &a).await;
    let done = completed_at(&app, &a).await;
    let before_a_closed = db::iso_at(chrono::DateTime::parse_from_rfc3339(&done).unwrap().with_timezone(&chrono::Utc) - ChronoDuration::milliseconds(400));

    submit(&app, &bot_id, "pb-5", &before_a_closed).await;
    let b = in_flight(&app, &run).await.expect("B 開出回合");
    finish(&app, &bot_id, "StopFailure", "pb-5", "").await;

    assert_eq!(status(&app, &b).await, "failed");
    assert!(assistant_texts(&app, &a).await.is_empty(), "A 的備援不被 B 的失敗收尾覆寫");
    assert_eq!(status(&app, &a).await, "completed_fallback");
}

#[tokio::test]
async fn a_submit_without_a_prompt_id_keeps_the_old_time_rule() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    submit(&app, &bot_id, "pa-6", &ago(3000)).await;
    let a = in_flight(&app, &run).await.expect("A 開出回合");
    finish(&app, &bot_id, "Stop", "pa-6", "A reply").await;
    let body = HookBody {
        bot_id: bot_id.clone(),
        provider: "claude".into(),
        payload: json!({"hook_event_name": "UserPromptSubmit", "session_id": SESSION, "prompt": "請跑測試"}),
        received_at: Some(ago(10_000)),
        truncated: false,
        run_id: None,
    };
    let event = store(&app, &body).await;
    crate::hookrecv::process_for(&app, &body, Some(&event)).await.unwrap();

    assert_eq!(turn_count(&app, &run).await, 1, "沒有 prompt_id 的送出照舊比時間，晚於收尾就丟掉");
    assert_eq!(status(&app, &a).await, "completed");
}

#[tokio::test]
async fn a_stop_that_arrives_before_its_own_submit_is_not_opened_twice() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    submit(&app, &bot_id, "pa-7", &ago(3000)).await;
    let a = in_flight(&app, &run).await.expect("A 開出回合");
    make_fallback(&app, &a).await;
    let done = completed_at(&app, &a).await;
    let before_a_closed = db::iso_at(chrono::DateTime::parse_from_rfc3339(&done).unwrap().with_timezone(&chrono::Utc) - ChronoDuration::milliseconds(400));

    finish(&app, &bot_id, "Stop", "pb-7", "B reply").await;
    assert_eq!(turn_count(&app, &run).await, 2, "B 的 Stop 先到，記成外部回合");
    submit(&app, &bot_id, "pb-7", &before_a_closed).await;

    assert_eq!(turn_count(&app, &run).await, 2, "同一個 prompt 的送出晚到，不再開一筆");
    assert!(in_flight(&app, &run).await.is_none());
    assert!(assistant_texts(&app, &a).await.is_empty());
}

#[tokio::test]
async fn a_replayed_stop_of_its_own_submit_adds_nothing() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    submit(&app, &bot_id, "pa-8", &ago(3000)).await;
    let a = in_flight(&app, &run).await.expect("A 開出回合");
    make_fallback(&app, &a).await;
    let done = completed_at(&app, &a).await;
    let before_a_closed = db::iso_at(chrono::DateTime::parse_from_rfc3339(&done).unwrap().with_timezone(&chrono::Utc) - ChronoDuration::milliseconds(400));
    submit(&app, &bot_id, "pb-8", &before_a_closed).await;
    let b = in_flight(&app, &run).await.expect("B 開出回合");

    finish(&app, &bot_id, "Stop", "pb-8", "B reply").await;
    finish(&app, &bot_id, "Stop", "pb-8", "B reply").await;

    assert_eq!(assistant_texts(&app, &b).await, ["B reply"], "重播的 Stop 不寫第二則");
    assert_eq!(turn_count(&app, &run).await, 2);
    assert!(assistant_texts(&app, &a).await.is_empty());
}

#[tokio::test]
async fn a_queued_message_reusing_a_closed_prompt_id_opens_its_own_turn() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    submit(&app, &bot_id, "p1", &ago(3000)).await;
    finish(&app, &bot_id, "Stop", "p1", "P1 reply").await;
    assert_eq!(turn_count(&app, &run).await, 1);

    let later = db::iso_at(chrono::Utc::now() + ChronoDuration::seconds(1));
    submit(&app, &bot_id, "p1", &later).await;

    let fresh = in_flight(&app, &run).await.expect("排隊訊息沿用已收掉的 prompt id，仍在收尾之後開出新回合");
    assert_eq!(user_texts(&app, &fresh).await, ["請跑測試"]);
    assert_eq!(turn_count(&app, &run).await, 2);
}

async fn submit_text(app: &Arc<App>, bot_id: &str, prompt_id: &str, received: &str, prompt: &str) -> String {
    let body = HookBody {
        bot_id: bot_id.to_string(),
        provider: "claude".into(),
        payload: json!({"hook_event_name": "UserPromptSubmit", "session_id": SESSION, "prompt_id": prompt_id, "prompt": prompt}),
        received_at: Some(received.to_string()),
        truncated: false,
        run_id: None,
    };
    let event = store(app, &body).await;
    crate::hookrecv::process_for(app, &body, Some(&event)).await.unwrap();
    event
}

async fn run_user_message_count(app: &Arc<App>, run: &str) -> i64 {
    sqlx::query_scalar("SELECT COUNT(*) FROM messages m JOIN turns t ON t.id=m.turn_id WHERE t.run_id=? AND m.role='user'")
        .bind(run)
        .fetch_one(&app.db)
        .await
        .unwrap()
}

#[tokio::test]
async fn a_task_notification_submit_writes_no_user_message_and_opens_no_turn() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    submit_text(&app, &bot_id, "bg-1", &ago(3000), "<task-notification>\n<task-id>bq0k6ohty</task-id>\n<status>completed</status>\n</task-notification>").await;
    assert_eq!(turn_count(&app, &run).await, 0, "背景工作完成的通知不是使用者的一句話，不開回合");
    assert_eq!(run_user_message_count(&app, &run).await, 0);

    submit(&app, &bot_id, "human-1", &ago(1000)).await;
    let turn = in_flight(&app, &run).await.expect("人打的字照常開回合");
    assert_eq!(user_texts(&app, &turn).await, ["請跑測試"]);
}

#[tokio::test]
async fn a_task_notification_submit_during_a_turn_leaves_that_turns_prompt_alone() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    submit(&app, &bot_id, "pa-1", &ago(3000)).await;
    let turn = in_flight(&app, &run).await.expect("人的送出開出回合");
    submit_text(&app, &bot_id, "bg-2", &ago(1000), "<task-notification>\n<task-id>bq0k6ohty</task-id>\n</task-notification>").await;
    assert_eq!(in_flight(&app, &run).await.as_deref(), Some(turn.as_str()));
    assert_eq!(user_texts(&app, &turn).await, ["請跑測試"]);
    assert_eq!(turn_count(&app, &run).await, 1);
}
