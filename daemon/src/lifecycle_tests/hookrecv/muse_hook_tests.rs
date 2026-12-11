use super::interrupt_hook_tests::{idle_run, in_flight, status, turn_count};
use super::*;
use crate::testing as tt;

fn fixture(name: &str, session: &str) -> Value {
    let path = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../crates/am-base/tests/fixtures/muse").join(name);
    let mut v: Value = serde_json::from_str(&std::fs::read_to_string(path).unwrap()).unwrap();
    v["session_id"] = json!(session);
    v
}

async fn muse_run(app: &Arc<App>, project_id: &str) -> (String, String, String) {
    let (bot_id, run) = idle_run(app, project_id).await;
    sqlx::query("UPDATE bots SET kind='muse' WHERE id=?").bind(&bot_id).execute(&app.db).await.unwrap();
    let session: String = sqlx::query_scalar("SELECT native_session_id FROM runs WHERE id=?").bind(&run).fetch_one(&app.db).await.unwrap();
    (bot_id, run, session)
}

async fn deliver(app: &Arc<App>, bot_id: &str, payload: Value) {
    let body = HookBody {
        bot_id: bot_id.to_string(),
        provider: "muse".into(),
        payload,
        received_at: Some(db::now()),
        truncated: false,
        run_id: None,
    };
    crate::hook_inbox::accept(&app.db, &body, crate::hook_inbox::Source::Http).await.unwrap();
    let (id, json): (String, String) = sqlx::query_as("SELECT id, body_json FROM hook_events WHERE bot_id=? ORDER BY rowid DESC LIMIT 1")
        .bind(bot_id)
        .fetch_one(&app.db)
        .await
        .unwrap();
    let stored: HookBody = serde_json::from_str(&json).unwrap();
    crate::hookrecv::process_for(app, &stored, Some(&id)).await.unwrap();
}

async fn texts(app: &Arc<App>, turn: &str, role: &str) -> Vec<String> {
    sqlx::query_scalar("SELECT content FROM messages WHERE turn_id=? AND role=? ORDER BY created_at")
        .bind(turn)
        .bind(role)
        .fetch_all(&app.db)
        .await
        .unwrap()
}

#[tokio::test]
async fn a_terminal_prompt_opens_a_turn_and_the_main_stop_closes_it_with_the_reply() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run, session) = muse_run(&app, &env.project_id).await;

    deliver(&app, &bot_id, fixture("user_prompt_submit.json", &session)).await;
    let turn = in_flight(&app, &run).await.expect("UserPromptSubmit 開出外部回合");
    assert_eq!(texts(&app, &turn, "user").await, ["Use your request_user_input tool to ask me: red or blue? Do nothing else."]);

    deliver(&app, &bot_id, fixture("notification.json", &session)).await;
    assert_eq!(in_flight(&app, &run).await.as_deref(), Some(turn.as_str()), "提問通知不收回合");

    deliver(&app, &bot_id, fixture("stop.json", &session)).await;
    assert!(in_flight(&app, &run).await.is_none());
    assert_eq!(texts(&app, &turn, "assistant").await, ["You chose Red."]);
    assert_eq!(turn_count(&app, &run).await, 1);

    deliver(&app, &bot_id, fixture("session_end.json", &session)).await;
    assert_eq!(turn_count(&app, &run).await, 1);
}

#[tokio::test]
async fn an_interrupt_with_the_turn_id_fails_the_turn_in_flight() {
    let env = tt::env().await;
    let app = env.app.clone();
    let (bot_id, run, session) = muse_run(&app, &env.project_id).await;
    let submit = fixture("user_prompt_submit.json", &session);
    let turn_id = submit["turn_id"].clone();
    deliver(&app, &bot_id, submit).await;
    let turn = in_flight(&app, &run).await.expect("回合在飛");

    deliver(&app, &bot_id, json!({"hook_event_name": "Interrupt", "session_id": session, "turn_id": turn_id, "source": "user"})).await;

    assert_eq!(status(&app, &turn).await, "failed");
}

#[tokio::test]
async fn a_resumed_muse_session_is_verified_or_reported_as_a_mismatch() {
    for (reported, outcome) in [("expected", "verified"), ("fresh", "mismatch")] {
        let env = tt::env().await;
        let app = env.app.clone();
        let (bot_id, run, session) = muse_run(&app, &env.project_id).await;
        let reported = if reported == "expected" { session.clone() } else { "01a265dc-0000-7000-8000-00000000f7e5".to_string() };
        sqlx::query("UPDATE runs SET resume_session_id=?, native_session_id=NULL WHERE id=?").bind(&session).bind(&run).execute(&app.db).await.unwrap();
        deliver(&app, &bot_id, fixture("session_start.json", &reported)).await;
        let (got, requested): (Option<String>, Option<String>) =
            sqlx::query_as("SELECT resume_outcome, resume_session_id FROM runs WHERE id=?").bind(&run).fetch_one(&app.db).await.unwrap();
        assert_eq!(got.as_deref(), Some(outcome), "{reported}");
        assert_eq!(requested, None);
    }
}
