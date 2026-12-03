use super::*;
use crate::lifecycle::interrupt_grace::{expect_interrupt_echo, pending_echo, InterruptedTurn};
use crate::testing as tt;
use chrono::{Duration as ChronoDuration, Utc};
use serde_json::Value;

const SESSION: &str = "sess-1";

/// 有 hook 的 claude bot＋活著的 run＋一筆在飛的回合。`native_turn` 是回合已記下的 claude prompt id（沒有就是 `None`）。
/// 回 (bot, run, turn)。
async fn live_turn(app: &Arc<App>, project_id: &str, native_turn: Option<&str>, created_at: &str) -> (String, String, String) {
    let bot_id = db::ulid();
    sqlx::query(
        "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, created_at)
         VALUES (?,?,?,'claude','[]',0,1,'tok',?)",
    )
    .bind(&bot_id)
    .bind(project_id)
    .bind(format!("aih-{}", &bot_id[bot_id.len() - 8..]))
    .bind(db::now())
    .execute(&app.db)
    .await
    .unwrap();
    let conv = db::conversation_id(&app.db, &bot_id).await.unwrap();
    let (run_id, turn_id) = (db::ulid(), db::ulid());
    sqlx::query(
        "INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at, native_session_id)
         VALUES (?,?,'running','working','ws-1',?,'agent','test',?,?)",
    )
    .bind(&run_id)
    .bind(&bot_id)
    .bind(format!("pane-{bot_id}"))
    .bind(db::now())
    .bind(SESSION)
    .execute(&app.db)
    .await
    .unwrap();
    sqlx::query(
        "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at, native_session_id, native_turn_id)
         VALUES (?,?,?,'web','in_flight','ok','跑一次測試',?,?,?)",
    )
    .bind(&turn_id)
    .bind(&conv)
    .bind(&run_id)
    .bind(created_at)
    .bind(native_turn.map(|_| SESSION))
    .bind(native_turn)
    .execute(&app.db)
    .await
    .unwrap();
    (bot_id, run_id, turn_id)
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

fn stop(bot_id: &str, prompt: &str) -> HookBody {
    HookBody {
        bot_id: bot_id.to_string(),
        provider: "claude".into(),
        payload: json!({"hook_event_name": "Stop", "session_id": SESSION, "prompt_id": prompt, "stop_hook_active": false}),
        received_at: None,
        truncated: false,
        run_id: None,
    }
}

async fn status(app: &Arc<App>, turn_id: &str) -> String {
    sqlx::query_scalar("SELECT status FROM turns WHERE id=?").bind(turn_id).fetch_one(&app.db).await.unwrap()
}

async fn turn_count(app: &Arc<App>, run_id: &str) -> i64 {
    sqlx::query_scalar("SELECT COUNT(*) FROM turns WHERE run_id=?").bind(run_id).fetch_one(&app.db).await.unwrap()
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
async fn without_a_recorded_prompt_an_interrupt_matches_only_when_it_came_after_the_turn_opened() {
    let env = tt::env().await;
    let app = env.app.clone();
    let opened = db::now();
    let (earlier_bot, _, earlier_turn) = live_turn(&app, &env.project_id, None, &opened).await;
    let before = (Utc::now() - ChronoDuration::seconds(5)).to_rfc3339();
    process(&app, &interrupt(&earlier_bot, "p-x", "user", None, Some(&before))).await.unwrap();
    assert_eq!(status(&app, &earlier_turn).await, "in_flight", "早於回合開出來的 Interrupt 不對它");

    let (later_bot, _, later_turn) = live_turn(&app, &env.project_id, None, &(Utc::now() - ChronoDuration::seconds(60)).to_rfc3339()).await;
    let after = (Utc::now() + ChronoDuration::seconds(5)).to_rfc3339();
    process(&app, &interrupt(&later_bot, "p-x", "user", None, Some(&after))).await.unwrap();
    assert_eq!(status(&app, &later_turn).await, "failed", "沒記 prompt id 時以時間對上");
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
async fn a_stop_after_the_interrupt_does_not_reopen_the_turn() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run, turn) = live_turn(&app, &env.project_id, Some("p-1"), &db::now()).await;
    process(&app, &interrupt(&bot_id, "p-1", "user", None, None)).await.unwrap();
    assert_eq!(status(&app, &turn).await, "failed");
    let before = turn_count(&app, &run).await;

    process(&app, &stop(&bot_id, "p-1")).await.unwrap();

    assert_eq!(status(&app, &turn).await, "failed", "之後的 Stop 不把它改回去");
    assert_eq!(turn_count(&app, &run).await, before, "也不開新的");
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
async fn a_terminal_prompt_records_its_prompt_id_so_the_interrupt_finds_its_turn() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run, _turn) = live_turn(&app, &env.project_id, None, &db::now()).await;
    sqlx::query("UPDATE turns SET status='completed', completed_at=? WHERE run_id=?").bind(db::now()).bind(&run).execute(&app.db).await.unwrap();
    sqlx::query("UPDATE runs SET agent_status='idle' WHERE id=?").bind(&run).execute(&app.db).await.unwrap();

    let submit = HookBody {
        bot_id: bot_id.clone(),
        provider: "claude".into(),
        payload: json!({"hook_event_name": "UserPromptSubmit", "session_id": SESSION, "prompt_id": "p-9", "prompt": "請跑測試"}),
        received_at: None,
        truncated: false,
        run_id: None,
    };
    process(&app, &submit).await.unwrap();
    let turn: String = sqlx::query_scalar("SELECT id FROM turns WHERE run_id=? AND status='in_flight'").bind(&run).fetch_one(&app.db).await.unwrap();

    process(&app, &interrupt(&bot_id, "p-9", "user", None, None)).await.unwrap();

    assert_eq!(status(&app, &turn).await, "failed");
}

#[tokio::test]
async fn a_recorded_claude_2_1_336_esc_closes_the_turn_it_interrupted() {
    let fixture: Value = serde_json::from_str(include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude_2.1.336_interrupt_hooks.json")).unwrap();
    let case = fixture["cases"].as_array().unwrap().iter().find(|c| c["name"] == "a_esc_mid_turn_after_skill_tool").unwrap();
    let events = case["events"].as_array().unwrap();
    let submit = events.iter().find(|e| e["hook"] == "UserPromptSubmit").unwrap()["p"].clone();
    let interrupt = events.iter().find(|e| e["hook"] == "Interrupt").unwrap()["p"].clone();
    let session = submit["session_id"].as_str().unwrap().to_string();
    let prompt = submit["prompt_id"].as_str().unwrap().to_string();

    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run, turn) = live_turn(&app, &env.project_id, None, &db::now()).await;
    sqlx::query("UPDATE runs SET native_session_id=? WHERE id=?").bind(&session).bind(&run).execute(&app.db).await.unwrap();
    sqlx::query("UPDATE turns SET native_session_id=?, native_turn_id=? WHERE id=?").bind(&session).bind(&prompt).bind(&turn).execute(&app.db).await.unwrap();

    let body = HookBody { bot_id: bot_id.clone(), provider: "claude".into(), payload: interrupt, received_at: None, truncated: false, run_id: None };
    process(&app, &body).await.unwrap();

    assert_eq!(status(&app, &turn).await, "failed", "真的 2.1.336 Esc 的 payload 收掉它的回合");
    assert!(pending_echo(&bot_id).is_some());
}
