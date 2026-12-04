use super::*;
use crate::lifecycle::interrupt_grace::{expect_interrupt_echo, pending_echo, InterruptedTurn};
use crate::testing as tt;
use chrono::{Duration as ChronoDuration, Utc};
use serde_json::Value;

const SESSION: &str = "sess-1";

/// 有 hook 的 claude bot＋活著的 run＋一筆在飛的 web 回合。`prompt` 是 claude 替那一則 prompt 編的 id（就是 `UserPromptSubmit`
/// 記下的那個，這裡直接記進記憶體）；沒有就是 `None`。回 (bot, run, turn)。
async fn live_turn(app: &Arc<App>, project_id: &str, prompt: Option<&str>, created_at: &str) -> (String, String, String) {
    let bot_id = db::ulid();
    insert_bot(app, project_id, &bot_id).await;
    let (run_id, turn_id) = (db::ulid(), db::ulid());
    insert_run(app, &bot_id, &run_id, "working").await;
    insert_turn(app, &bot_id, &run_id, &turn_id, "in_flight", created_at).await;
    if let Some(prompt) = prompt {
        crate::lifecycle::remember_prompt(&bot_id, &run_id, &turn_id, prompt);
    }
    (bot_id, run_id, turn_id)
}

/// 活著、閒著的 run，沒有在飛的回合：終端送出的 `UserPromptSubmit` 才會開回合。
pub(super) async fn idle_run(app: &Arc<App>, project_id: &str) -> (String, String) {
    let bot_id = db::ulid();
    insert_bot(app, project_id, &bot_id).await;
    let run_id = db::ulid();
    insert_run(app, &bot_id, &run_id, "idle").await;
    (bot_id, run_id)
}

async fn insert_bot(app: &Arc<App>, project_id: &str, bot_id: &str) {
    sqlx::query(
        "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, created_at)
         VALUES (?,?,?,'claude','[]',0,1,'tok',?)",
    )
    .bind(bot_id)
    .bind(project_id)
    .bind(format!("aih-{}", &bot_id[bot_id.len() - 8..]))
    .bind(db::now())
    .execute(&app.db)
    .await
    .unwrap();
}

async fn insert_run(app: &Arc<App>, bot_id: &str, run_id: &str, agent_status: &str) {
    sqlx::query(
        "INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at, native_session_id)
         VALUES (?,?,'running',?,'ws-1',?,'agent','test',?,?)",
    )
    .bind(run_id)
    .bind(bot_id)
    .bind(agent_status)
    .bind(format!("pane-{run_id}"))
    .bind(db::now())
    .bind(SESSION)
    .execute(&app.db)
    .await
    .unwrap();
}

async fn insert_turn(app: &Arc<App>, bot_id: &str, run_id: &str, turn_id: &str, status: &str, created_at: &str) {
    let conv = db::conversation_id(&app.db, bot_id).await.unwrap();
    sqlx::query(
        "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at)
         VALUES (?,?,?,'web',?,'ok','跑一次測試',?)",
    )
    .bind(turn_id)
    .bind(&conv)
    .bind(run_id)
    .bind(status)
    .bind(created_at)
    .execute(&app.db)
    .await
    .unwrap();
}

fn submit(bot_id: &str, prompt_id: &str) -> HookBody {
    HookBody {
        bot_id: bot_id.to_string(),
        provider: "claude".into(),
        payload: json!({"hook_event_name": "UserPromptSubmit", "session_id": SESSION, "prompt_id": prompt_id, "prompt": "請跑測試"}),
        received_at: None,
        truncated: false,
        run_id: None,
    }
}

fn interrupt(bot_id: &str, prompt: &str, source: &str, agent: Option<&str>, received: Option<&str>) -> HookBody {
    let mut payload = json!({
        "hook_event_name": "Interrupt", "session_id": SESSION, "prompt_id": prompt,
        "source": source, "via": "terminal", "reason": "stop", "permission_mode": "bypassPermissions",
    });
    if let Some(a) = agent {
        payload["agent_id"] = json!(a);
    }
    HookBody {
        bot_id: bot_id.to_string(),
        provider: "claude".into(),
        payload,
        received_at: received.map(String::from),
        truncated: false,
        run_id: None,
    }
}

fn stop(bot_id: &str, prompt: &str, reply: &str) -> HookBody {
    HookBody {
        bot_id: bot_id.to_string(),
        provider: "claude".into(),
        payload: json!({"hook_event_name": "Stop", "session_id": SESSION, "prompt_id": prompt, "stop_hook_active": false, "last_assistant_message": reply}),
        received_at: None,
        truncated: false,
        run_id: None,
    }
}

pub(super) async fn status(app: &Arc<App>, turn_id: &str) -> String {
    sqlx::query_scalar("SELECT status FROM turns WHERE id=?").bind(turn_id).fetch_one(&app.db).await.unwrap()
}

pub(super) async fn turn_count(app: &Arc<App>, run_id: &str) -> i64 {
    sqlx::query_scalar("SELECT COUNT(*) FROM turns WHERE run_id=?").bind(run_id).fetch_one(&app.db).await.unwrap()
}

pub(super) async fn in_flight(app: &Arc<App>, run_id: &str) -> Option<String> {
    sqlx::query_scalar("SELECT id FROM turns WHERE run_id=? AND status='in_flight'").bind(run_id).fetch_optional(&app.db).await.unwrap()
}

#[tokio::test]
async fn an_interrupt_closes_the_turn_that_owns_its_prompt_and_grants_a_user_esc_grace() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, _run, turn) = live_turn(&app, &env.project_id, Some("p-1"), &db::now()).await;

    process(&app, &interrupt(&bot_id, "p-1", "user", None, None)).await.unwrap();

    assert_eq!(status(&app, &turn).await, "failed");
    let pending = pending_echo(&bot_id).expect("使用者的 Esc 記下被中斷的回合");
    assert_eq!(pending.turn_id.as_deref(), Some(turn.as_str()));
}

#[tokio::test]
async fn an_interrupt_for_another_prompt_leaves_the_turn_alone() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, _run, turn) = live_turn(&app, &env.project_id, Some("p-1"), &db::now()).await;

    process(&app, &interrupt(&bot_id, "p-2", "user", None, None)).await.unwrap();

    assert_eq!(status(&app, &turn).await, "in_flight", "prompt_id 對不上的 Interrupt 不動在飛的回合");
    assert!(pending_echo(&bot_id).is_none());
}

#[tokio::test]
async fn without_a_remembered_prompt_an_interrupt_changes_nothing_even_after_the_turn_opened() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, _run, turn) = live_turn(&app, &env.project_id, None, &(Utc::now() - ChronoDuration::seconds(60)).to_rfc3339()).await;
    let after = (Utc::now() + ChronoDuration::seconds(5)).to_rfc3339();

    process(&app, &interrupt(&bot_id, "p-x", "user", None, Some(&after))).await.unwrap();

    assert_eq!(status(&app, &turn).await, "in_flight", "沒記下 prompt id 就不靠時間猜");
    assert!(pending_echo(&bot_id).is_none());
}

#[tokio::test]
async fn an_interrupt_for_the_old_turn_does_not_close_a_newer_turn_that_started_before_it_arrived() {
    let env = tt::env().await;
    let app = env.app.clone();
    let opened = db::now();
    let (bot_id, run, old) = live_turn(&app, &env.project_id, Some("p-1"), &opened).await;
    sqlx::query("UPDATE turns SET status='failed', completed_at=? WHERE id=?").bind(db::now()).bind(&old).execute(&app.db).await.unwrap();
    let newer = db::ulid();
    insert_turn(&app, &bot_id, &run, &newer, "in_flight", &db::now()).await;
    let arrived = (Utc::now() + ChronoDuration::seconds(5)).to_rfc3339();

    process(&app, &interrupt(&bot_id, "p-1", "user", None, Some(&arrived))).await.unwrap();

    assert_eq!(status(&app, &newer).await, "in_flight", "插隊送出的新訊息不被舊回合的 Esc 收掉");
    assert!(pending_echo(&bot_id).is_none(), "也不給寬限");
}

#[tokio::test]
async fn a_sub_agent_interrupt_is_ignored() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, _run, turn) = live_turn(&app, &env.project_id, Some("p-1"), &db::now()).await;

    process(&app, &interrupt(&bot_id, "p-1", "user", Some("agent-7"), None)).await.unwrap();

    assert_eq!(status(&app, &turn).await, "in_flight", "帶 agent_id 的是子 agent 的，不收主回合");
    assert!(pending_echo(&bot_id).is_none());
}

#[tokio::test]
async fn a_late_interrupt_after_the_turn_closed_changes_nothing() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run, turn) = live_turn(&app, &env.project_id, Some("p-1"), &db::now()).await;
    sqlx::query("UPDATE turns SET status='completed' WHERE id=?").bind(&turn).execute(&app.db).await.unwrap();
    let before = turn_count(&app, &run).await;

    process(&app, &interrupt(&bot_id, "p-1", "user", None, None)).await.unwrap();

    assert_eq!(status(&app, &turn).await, "completed");
    assert_eq!(turn_count(&app, &run).await, before, "晚到的 Interrupt 不開新回合");
    assert!(pending_echo(&bot_id).is_none());
}

#[tokio::test]
async fn a_late_stop_does_not_revert_the_interrupted_turn_and_keeps_its_reply() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run, turn) = live_turn(&app, &env.project_id, Some("p-1"), &db::now()).await;
    process(&app, &interrupt(&bot_id, "p-1", "user", None, None)).await.unwrap();
    assert_eq!(status(&app, &turn).await, "failed");

    process(&app, &stop(&bot_id, "p-1", "Done.")).await.unwrap();

    assert_eq!(status(&app, &turn).await, "failed", "被收掉的那筆不會從 failed 變回去");
    let kept: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM messages m JOIN turns t ON t.id = m.turn_id WHERE t.run_id=? AND m.role='assistant' AND m.content='Done.'",
    )
    .bind(&run)
    .fetch_one(&app.db)
    .await
    .unwrap();
    assert_eq!(kept, 1, "Stop 帶的回覆文字沒有遺失");
}

#[tokio::test]
async fn a_non_user_interrupt_closes_the_turn_without_grace() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, _run, turn) = live_turn(&app, &env.project_id, Some("p-1"), &db::now()).await;

    process(&app, &interrupt(&bot_id, "p-1", "tool", None, None)).await.unwrap();

    assert_eq!(status(&app, &turn).await, "failed");
    assert!(pending_echo(&bot_id).is_none(), "非使用者來源不給接管寬限");
}

#[tokio::test]
async fn a_user_esc_the_web_already_recorded_does_not_extend_the_grace_again() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run, turn) = live_turn(&app, &env.project_id, Some("p-1"), &db::now()).await;
    let noted_at = Utc::now() - ChronoDuration::seconds(10);
    expect_interrupt_echo(
        &bot_id,
        InterruptedTurn {
            run_id: run.clone(),
            turn_id: Some(turn.clone()),
            session_id: Some(SESSION.into()),
            prompt_id: Some("p-1".into()),
            at: noted_at,
        },
    );

    process(&app, &interrupt(&bot_id, "p-1", "user", None, None)).await.unwrap();

    assert_eq!(status(&app, &turn).await, "failed");
    let pending = pending_echo(&bot_id).expect("網頁記下的那筆還在");
    assert_eq!(pending.at, noted_at, "同一回合不重記，寬限不延長");
}

#[tokio::test]
async fn a_terminal_prompt_remembers_its_prompt_id_so_the_interrupt_finds_its_turn() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;

    process(&app, &submit(&bot_id, "p-9")).await.unwrap();
    let turn = in_flight(&app, &run).await.expect("終端送出開出一筆在飛的回合");

    process(&app, &interrupt(&bot_id, "p-9", "user", None, None)).await.unwrap();

    assert_eq!(status(&app, &turn).await, "failed");
}

#[tokio::test]
async fn a_terminal_submit_that_fell_back_takes_the_real_reply_when_its_stop_arrives() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    process(&app, &submit(&bot_id, "p-5")).await.unwrap();
    let turn = in_flight(&app, &run).await.expect("終端送出開出一筆在飛的回合");
    sqlx::query("UPDATE turns SET status='completed_fallback', completed_at=? WHERE id=?").bind(db::now()).bind(&turn).execute(&app.db).await.unwrap();

    process(&app, &stop(&bot_id, "p-5", "Done.")).await.unwrap();

    assert_eq!(status(&app, &turn).await, "completed", "真的 Stop 到了，完整回覆換上去");
    assert_eq!(turn_count(&app, &run).await, 1, "只有一筆回合");
    let reply: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='assistant' AND content='Done.'")
        .bind(&turn).fetch_one(&app.db).await.unwrap();
    assert_eq!(reply, 1);
}

#[tokio::test]
async fn a_repeated_submit_of_a_closed_prompt_opens_its_turn_without_failing() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    process(&app, &submit(&bot_id, "p-7")).await.unwrap();
    let first = in_flight(&app, &run).await.unwrap();
    sqlx::query("UPDATE turns SET status='completed', completed_at=? WHERE id=?").bind(db::now()).bind(&first).execute(&app.db).await.unwrap();

    process(&app, &submit(&bot_id, "p-7")).await.expect("同一個 prompt_id 的第二則不因唯一鍵失敗而重試");

    let second = in_flight(&app, &run).await.expect("開出第二筆在飛的回合");
    assert_ne!(second, first);
}

#[tokio::test]
async fn a_recorded_claude_2_1_336_esc_closes_the_turn_it_interrupted() {
    let fixture: Value = serde_json::from_str(include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude_2.1.336_interrupt_hooks.json")).unwrap();
    let case = fixture["cases"].as_array().unwrap().iter().find(|c| c["name"] == "a_esc_mid_turn_after_skill_tool").unwrap();
    let events = case["events"].as_array().unwrap();
    let mut submit_payload = events.iter().find(|e| e["hook"] == "UserPromptSubmit").unwrap()["p"].clone();
    submit_payload["prompt"] = json!("請跑測試");
    let interrupt_payload = events.iter().find(|e| e["hook"] == "Interrupt").unwrap()["p"].clone();
    let session = submit_payload["session_id"].as_str().unwrap().to_string();

    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run) = idle_run(&app, &env.project_id).await;
    sqlx::query("UPDATE runs SET native_session_id=? WHERE id=?").bind(&session).bind(&run).execute(&app.db).await.unwrap();
    let body = HookBody { bot_id: bot_id.clone(), provider: "claude".into(), payload: submit_payload, received_at: None, truncated: false, run_id: None };
    process(&app, &body).await.unwrap();
    let turn = in_flight(&app, &run).await.expect("真的 2.1.336 送出的 UserPromptSubmit 開出回合");

    let body = HookBody { bot_id: bot_id.clone(), provider: "claude".into(), payload: interrupt_payload, received_at: None, truncated: false, run_id: None };
    process(&app, &body).await.unwrap();

    assert_eq!(status(&app, &turn).await, "failed", "真的 2.1.336 Esc 的 payload 收掉它的回合");
    assert!(pending_echo(&bot_id).is_some());
}
