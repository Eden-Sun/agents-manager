//! #2146：agy 的 Stop 帶 `fullyIdle:false`、herdr 報 idle 時，5 秒終端備援不能把還在工作的回合收掉
//! （2026-11-17 agi1：前景 `○ Running (wait-log.py …)`＋背景 task 還在跑，被收成 completed_fallback）。
use crate::lifecycle_tests::prelude::*;
use crate::lifecycle::*;
use crate::lifecycle::poller::*;
use crate::lifecycle::poller::test_seams::*;

use crate::hookrecv::{process, HookBody};
use crate::lifecycle::run_state::{a_turn, turn_status};
use crate::testing as tt;
use serde_json::json;

const RULE: &str = "────────────────────────────────────────────────────────";
fn idle_screen() -> String {
    format!("● 做完了 ALPHA\n{RULE}\n>\n{RULE}\n  Gemini 3.8 Flash · high\n")
}
fn busy_screen() -> String {
    format!("○ Running (wait-log.py --timeout 540 · 12s)\n{RULE}\n>\n{RULE}\n● [09:18:37] wait-log.py running\nesc to cancel   Gemini 3.8 Flash · high · 1 task(s) · /tasks\n")
}

struct F {
    env: tt::Env,
    bot_id: String,
    run_id: String,
}

async fn fixture() -> F {
    let env = tt::env().await;
    let bot = tt::claude_bot(&env.app, &env.project_id, "agy-nonidle").await;
    sqlx::query("UPDATE bots SET kind='agy' WHERE id=?").bind(&bot.id).execute(&env.app.db).await.unwrap();
    let run_id = tt::fake_run(&env.app, &bot.id).await;
    env.herdr.set_screen(&format!("pane-{}", bot.id), &idle_screen());
    F { env, bot_id: bot.id, run_id }
}

async fn stop(f: &F, fully_idle: bool) {
    let payload = json!({"hookEventName": "Stop", "conversationId": "c-1", "terminationReason": "NO_TOOL_CALL", "fullyIdle": fully_idle,
        "lastAssistantMessage": "ALPHA", "lastUserMessage": "go"});
    let body = HookBody { bot_id: f.bot_id.clone(), provider: "agy".into(), payload, received_at: None, truncated: false, run_id: None };
    process(&f.env.app, &body).await.unwrap();
}

#[tokio::test]
async fn fully_idle_false_stop_keeps_the_turn_in_flight_through_the_fallback_then_fully_idle_closes_it_once() {
    let f = fixture().await;
    let app = f.env.app.clone();
    let a = a_turn(&app, &f.bot_id, Some(&f.run_id), "in_flight").await;

    stop(&f, false).await;
    assert_eq!(turn_status(&app, &a).await, "in_flight", "fullyIdle:false 不收回合");
    assert!(!try_fallback(&app, &f.run_id, Some(&a)).await.unwrap(), "畫面看起來閒置，但證據還在：備援不收");
    assert_eq!(turn_status(&app, &a).await, "in_flight");

    stop(&f, true).await;
    assert_eq!(turn_status(&app, &a).await, "completed", "之後的 fullyIdle:true 正常收");
    stop(&f, true).await;
    let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='assistant'").bind(&a).fetch_one(&app.db).await.unwrap();
    assert_eq!(n, 1, "只收一次");
}

#[tokio::test]
async fn evidence_from_an_old_turn_does_not_affect_a_new_turn() {
    let f = fixture().await;
    let app = f.env.app.clone();
    let a = a_turn(&app, &f.bot_id, Some(&f.run_id), "in_flight").await;
    stop(&f, false).await;
    assert!(crate::lifecycle::agy_busy::holds(&f.run_id, &a));
    crate::lifecycle::turn_controller::set_status(&app.db, &a, "in_flight", "completed", "test").await.unwrap();
    let b = a_turn(&app, &f.bot_id, Some(&f.run_id), "in_flight").await;
    assert!(!crate::lifecycle::agy_busy::holds(&f.run_id, &b));
    assert!(try_fallback(&app, &f.run_id, Some(&b)).await.unwrap());
    assert_eq!(turn_status(&app, &b).await, "completed_fallback");
}

#[tokio::test]
async fn working_and_idle_again_is_not_proof_that_the_background_work_is_done() {
    let f = fixture().await;
    let app = f.env.app.clone();
    let a = a_turn(&app, &f.bot_id, Some(&f.run_id), "in_flight").await;
    stop(&f, false).await;
    crate::lifecycle::stuck_turns::observe_at(&f.run_id, "working", std::time::Instant::now());
    crate::lifecycle::stuck_turns::observe_at(&f.run_id, "idle", std::time::Instant::now());
    assert!(!try_fallback(&app, &f.run_id, Some(&a)).await.unwrap());
    assert_eq!(turn_status(&app, &a).await, "in_flight");
}

#[tokio::test]
async fn a_busy_agy_screen_blocks_the_fallback_even_without_hook_evidence() {
    let f = fixture().await;
    let app = f.env.app.clone();
    f.env.herdr.set_screen(&format!("pane-{}", f.bot_id), &busy_screen());
    let a = a_turn(&app, &f.bot_id, Some(&f.run_id), "in_flight").await;
    assert!(!try_fallback(&app, &f.run_id, Some(&a)).await.unwrap());
    assert_eq!(turn_status(&app, &a).await, "in_flight");
}

#[tokio::test]
async fn statusline_task_count_and_agent_state_hold_the_turn_then_release_when_idle_and_zero_tasks() {
    let f = fixture().await;
    let app = f.env.app.clone();
    let a = a_turn(&app, &f.bot_id, Some(&f.run_id), "in_flight").await;

    let bg_state = json!({
        "hookEventName": "state",
        "conversation_id": "c-1",
        "agent_state": "idle",
        "task_count": 1,
        "pending_input_count": 0,
        "tool_confirmation_pending": false
    });
    process(&app, &HookBody { bot_id: f.bot_id.clone(), provider: "agy".into(), payload: bg_state, received_at: None, truncated: false, run_id: None }).await.unwrap();
    assert!(crate::lifecycle::agy_busy::holds(&f.run_id, &a), "task_count > 0 必須擋住備援");
    assert!(!try_fallback(&app, &f.run_id, Some(&a)).await.unwrap());
    assert_eq!(turn_status(&app, &a).await, "in_flight");

    stop(&f, false).await;
    let idle_state = json!({
        "hookEventName": "state",
        "conversation_id": "c-1",
        "agent_state": "idle",
        "task_count": 0,
        "pending_input_count": 0,
        "tool_confirmation_pending": false
    });
    process(&app, &HookBody { bot_id: f.bot_id.clone(), provider: "agy".into(), payload: idle_state, received_at: None, truncated: false, run_id: None }).await.unwrap();
    assert!(!crate::lifecycle::agy_busy::holds(&f.run_id, &a), "statusLine 回報 idle + task_count=0 解除忙碌證據");
    assert!(try_fallback(&app, &f.run_id, Some(&a)).await.unwrap());
    assert_eq!(turn_status(&app, &a).await, "completed_fallback");
}

fn quota_screen() -> String {
    format!("⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in\n1h5m40s.\nError ID: aaae52fd-1\n{RULE}\n>\n{RULE}\n? for shortcuts   auto · Gemini 4 Carbon · high\n")
}

#[tokio::test]
async fn an_agy_quota_banner_closes_the_turn_as_a_limit_hit_even_while_hooks_are_quiet_or_busy() {
    let f = fixture().await;
    let app = f.env.app.clone();
    let a = a_turn(&app, &f.bot_id, Some(&f.run_id), "in_flight").await;
    stop(&f, false).await;
    f.env.herdr.set_screen(&format!("pane-{}", f.bot_id), &quota_screen());
    assert!(try_fallback(&app, &f.run_id, Some(&a)).await.unwrap(), "撞限橫幅就收，不再輪詢");
    assert_eq!(turn_status(&app, &a).await, "failed");
    let hit = app.quotas.lock().await.values().filter_map(|q| q.limit_hit.clone()).next();
    let hit = hit.expect("記了 quota limit_hit");
    assert!(hit.message.contains("Individual quota reached") && hit.until.is_some(), "{hit:?}");
    assert_eq!(hit.bucket.as_deref(), Some(am_base::quota::AGY_GEMINI_BUCKET));
}

#[tokio::test]
async fn an_agy_idle_screen_without_a_quota_banner_is_unchanged() {
    let f = fixture().await;
    let app = f.env.app.clone();
    let a = a_turn(&app, &f.bot_id, Some(&f.run_id), "in_flight").await;
    assert!(try_fallback(&app, &f.run_id, Some(&a)).await.unwrap());
    assert_eq!(turn_status(&app, &a).await, "completed_fallback");
    assert!(app.quotas.lock().await.values().all(|q| q.limit_hit.is_none()));
}

async fn stop_at(f: &F, fully_idle: bool, at: &str) {
    let payload = json!({"hookEventName": "Stop", "conversationId": "c-1", "terminationReason": "NO_TOOL_CALL", "fullyIdle": fully_idle,
        "lastAssistantMessage": "SEG", "lastUserMessage": "go"});
    let body = HookBody { bot_id: f.bot_id.clone(), provider: "agy".into(), payload, received_at: Some(at.into()), truncated: false, run_id: None };
    process(&f.env.app, &body).await.unwrap();
}

async fn idle_status_at(f: &F, at: &str) {
    let payload = json!({"hookEventName": "state", "conversation_id": "c-1", "agent_state": "idle", "task_count": 0,
        "pending_input_count": 0, "tool_confirmation_pending": false});
    let body = HookBody { bot_id: f.bot_id.clone(), provider: "agy".into(), payload, received_at: Some(at.into()), truncated: false, run_id: None };
    process(&f.env.app, &body).await.unwrap();
}

async fn stored_not_idle_at(app: &crate::state::App, turn: &str) -> Option<i64> {
    sqlx::query_scalar("SELECT agy_not_idle_at FROM turns WHERE id = ?").bind(turn).fetch_one(&app.db).await.unwrap()
}

#[tokio::test]
async fn a_late_false_older_than_a_newer_idle_status_never_locks_the_turn_even_after_a_restart() {
    let f = fixture().await;
    let app = f.env.app.clone();
    let a = a_turn(&app, &f.bot_id, Some(&f.run_id), "in_flight").await;
    idle_status_at(&f, "2026-12-03T10:00:00.000Z").await;
    idle_status_at(&f, "2026-12-03T10:00:20.000Z").await;
    crate::lifecycle::agy_busy::forget_for_test(&f.run_id);
    stop_at(&f, false, "2026-12-03T10:00:10.000Z").await;
    assert!(!crate::lifecycle::agy_busy::holds(&f.run_id, &a), "10 秒的 false 比 20 秒的 idle 舊，不能留證據");
    assert_eq!(stored_not_idle_at(&app, &a).await, None, "也不寫進資料庫");
    assert_eq!(turn_status(&app, &a).await, "in_flight");
    crate::lifecycle::agy_busy::forget_for_test(&f.run_id);
    let run = crate::db::run(&app.db, &f.run_id).await.unwrap().unwrap();
    assert!(!crate::lifecycle::agy_busy::is_held_stored(&app.db, &run, &a).await.unwrap(), "重啟後仍不鎖");
}

#[tokio::test]
async fn an_older_idle_stop_does_not_close_a_turn_whose_newer_false_stop_is_on_record() {
    let f = fixture().await;
    let app = f.env.app.clone();
    let a = a_turn(&app, &f.bot_id, Some(&f.run_id), "in_flight").await;
    stop_at(&f, false, "2026-12-03T10:00:20.000Z").await;
    assert!(stored_not_idle_at(&app, &a).await.is_some());
    stop_at(&f, true, "2026-12-03T10:00:10.000Z").await;
    assert_eq!(turn_status(&app, &a).await, "in_flight", "較舊的 fullyIdle:true 不收回合");
    assert!(crate::lifecycle::agy_busy::holds(&f.run_id, &a), "也不清掉較新的 false");
    assert!(stored_not_idle_at(&app, &a).await.is_some(), "資料庫的證據保留");
    stop_at(&f, true, "2026-12-03T10:00:30.000Z").await;
    assert_eq!(turn_status(&app, &a).await, "completed", "比證據新的 true 照常收");
}
