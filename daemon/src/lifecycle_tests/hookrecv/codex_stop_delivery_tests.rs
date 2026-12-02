#![allow(dead_code, unused_imports)]
use super::*;
use super::*;
use crate::testing as tt;

struct CodexFixture {
    env: tt::Env,
    bot_id: String,
    run_id: String,
    conv_id: String,
    turn_id: String,
}

async fn setup_codex_fixture(session: &str, _native_turn: &str) -> CodexFixture {
    let env = tt::env().await;
    let app = env.app.clone();
    let bot = tt::claude_bot(&app, &env.project_id, "codex-test-bot").await;
    sqlx::query("UPDATE bots SET kind = 'codex' WHERE id = ?")
        .bind(&bot.id)
        .execute(&app.db)
        .await
        .unwrap();

    let run_id = tt::fake_run(&app, &bot.id).await;
    sqlx::query("UPDATE runs SET native_session_id = ? WHERE id = ?")
        .bind(session)
        .bind(&run_id)
        .execute(&app.db)
        .await
        .unwrap();

    let conv_id = db::conversation_id(&app.db, &bot.id).await.unwrap();
    let turn_id = db::ulid();
    let now = db::now();
    sqlx::query(
        "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, native_session_id, native_turn_id, created_at, delivered_at)
         VALUES (?,?,?,'web','in_flight','ok','hello codex',?,NULL,?,?)",
    )
    .bind(&turn_id)
    .bind(&conv_id)
    .bind(&run_id)
    .bind(session)
    .bind(&now)
    .bind(&now)
    .execute(&app.db)
    .await
    .unwrap();

    CodexFixture {
        env,
        bot_id: bot.id,
        run_id,
        conv_id,
        turn_id,
    }
}

#[cfg(unix)]
#[tokio::test]
async fn codex_pre_tool_failure_is_logged_from_stop_and_legacy_notify() {
    use tracing::instrument::WithSubscriber;

    #[derive(Clone, Default)]
    struct Log(std::sync::Arc<std::sync::Mutex<Vec<u8>>>);

    impl std::io::Write for Log {
        fn write(&mut self, bytes: &[u8]) -> std::io::Result<usize> {
            self.0.lock().unwrap().extend_from_slice(bytes);
            Ok(bytes.len())
        }

        fn flush(&mut self) -> std::io::Result<()> {
            Ok(())
        }
    }

    for legacy in [false, true] {
        let (session, native_turn) = ("session-guard", "turn-guard");
        let f = setup_codex_fixture(session, native_turn).await;
        let home = f.env.dir.canonicalize().unwrap().join("codex");
        let date = home.join("sessions/2026/12/02");
        std::fs::create_dir_all(&date).unwrap();
        let path = date.join(format!("rollout-2026-12-02T02-35-17-{session}.jsonl"));
        std::fs::write(&path, concat!(
            r#"{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_guard","internal_chat_message_metadata_passthrough":{"turn_id":"turn-guard"}}}"#,
            "\n",
            r#"{"type":"response_item","payload":{"type":"function_call_output","output":"Command blocked by PreToolUse hook: PreToolUse hook failed. This hook is configured to block continuation on failure. Command: private-fixture-command","call_id":"call_guard","internal_chat_message_metadata_passthrough":{"turn_id":"turn-guard"}}}"#,
            "\n",
        )).unwrap();
        let app = &f.env.app;
        sqlx::query("UPDATE bots SET env_json = ? WHERE id = ?")
            .bind(json!({"CODEX_HOME": home}).to_string())
            .bind(&f.bot_id)
            .execute(&app.db)
            .await
            .unwrap();
        let payload = if legacy {
            json!({"type": "agent-turn-complete", "thread-id": session, "turn-id": native_turn, "last-assistant-message": "done"})
        } else {
            json!({"hook_event_name": "Stop", "session_id": session, "turn_id": native_turn, "last_assistant_message": "done", "transcript_path": path})
        };
        let body = HookBody {
            bot_id: f.bot_id.clone(), provider: "codex".into(), payload,
            received_at: Some(db::now()), truncated: false, run_id: Some(f.run_id.clone()),
        };
        let log = Log::default();
        let writer = log.clone();
        let subscriber = tracing_subscriber::fmt().without_time().with_ansi(false)
            .with_writer(move || writer.clone()).finish();
        async {
            process(app, &body).await.unwrap();
            process(app, &body).await.unwrap();
        }.with_subscriber(subscriber).await;
        let bytes = log.0.lock().unwrap();
        let contents = std::str::from_utf8(&bytes).unwrap();
        let blocks: Vec<_> = contents.lines().filter(|l| l.contains("codex PreToolUse hook blocked a tool")).collect();
        assert_eq!(blocks.len(), 1, "{contents}");
        assert!(blocks[0].contains("exec_command") && blocks[0].contains("call_guard") && blocks[0].contains("hook_failed"));
        assert!(!contents.contains("private-fixture-command"));
        let status: String = sqlx::query_scalar("SELECT status FROM turns WHERE id = ?")
            .bind(&f.turn_id).fetch_one(&app.db).await.unwrap();
        assert_eq!(status, "completed");
    }
}

#[tokio::test]
async fn codex_process_single_completion_order_legacy_then_stop() {
    let session = "sess-codex-ord1";
    let native_turn = "turn-native-001";
    let f = setup_codex_fixture(session, native_turn).await;

    let legacy_notify = HookBody {
        bot_id: f.bot_id.clone(),
        provider: "codex".into(),
        payload: json!({
            "type": "agent-turn-complete",
            "thread-id": session,
            "turn-id": native_turn,
            "input-messages": ["hello codex"],
            "last-assistant-message": "Legacy assistant reply"
        }),
        received_at: Some(db::iso_in(1)),
        truncated: false,
        run_id: Some(f.run_id.clone()),
    };

    let new_stop = HookBody {
        bot_id: f.bot_id.clone(),
        provider: "codex".into(),
        payload: json!({
            "hook_event_name": "Stop",
            "session_id": session,
            "turn_id": native_turn,
            "last_assistant_message": "Duplicate stop reply",
            "stop_hook_active": false
        }),
        received_at: Some(db::iso_in(2)),
        truncated: false,
        run_id: Some(f.run_id.clone()),
    };

    process(&f.env.app, &legacy_notify).await.unwrap();

    let (status, nat_sess, nat_turn): (String, Option<String>, Option<String>) = sqlx::query_as(
        "SELECT status, native_session_id, native_turn_id FROM turns WHERE id = ?",
    )
    .bind(&f.turn_id)
    .fetch_one(&f.env.app.db)
    .await
    .unwrap();
    assert_eq!(status, "completed");
    assert_eq!(nat_sess.as_deref(), Some(session));
    assert_eq!(nat_turn.as_deref(), Some(native_turn));

    let total_turns: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM turns WHERE conversation_id = ?")
        .bind(&f.conv_id)
        .fetch_one(&f.env.app.db)
        .await
        .unwrap();
    assert_eq!(total_turns, 1, "不准產生額外 external turn");

    let msgs: Vec<(String, String)> = sqlx::query_as(
        "SELECT role, content FROM messages WHERE turn_id = ? AND role = 'assistant'",
    )
    .bind(&f.turn_id)
    .fetch_all(&f.env.app.db)
    .await
    .unwrap();
    assert_eq!(msgs.len(), 1, "剛好單一 assistant message");
    assert_eq!(msgs[0].1, "Legacy assistant reply");

    process(&f.env.app, &new_stop).await.unwrap();

    let (status2, total_turns2): (String, i64) = (
        sqlx::query_scalar("SELECT status FROM turns WHERE id = ?").bind(&f.turn_id).fetch_one(&f.env.app.db).await.unwrap(),
        sqlx::query_scalar("SELECT COUNT(*) FROM turns WHERE conversation_id = ?").bind(&f.conv_id).fetch_one(&f.env.app.db).await.unwrap(),
    );
    assert_eq!(status2, "completed");
    assert_eq!(total_turns2, 1, "Stop 重複到達仍為單一 turn");

    let msgs2: Vec<(String, String)> = sqlx::query_as(
        "SELECT role, content FROM messages WHERE turn_id = ? AND role = 'assistant'",
    )
    .bind(&f.turn_id)
    .fetch_all(&f.env.app.db)
    .await
    .unwrap();
    assert_eq!(msgs2.len(), 1, "重複 completion 不可產生第二個 assistant message");
    assert_eq!(msgs2[0].1, "Legacy assistant reply", "原回覆不可被覆蓋");
}

#[tokio::test]
async fn codex_process_single_completion_order_stop_then_legacy() {
    let session = "sess-codex-ord2";
    let native_turn = "turn-native-002";
    let f = setup_codex_fixture(session, native_turn).await;

    let new_stop = HookBody {
        bot_id: f.bot_id.clone(),
        provider: "codex".into(),
        payload: json!({
            "hook_event_name": "Stop",
            "session_id": session,
            "turn_id": native_turn,
            "last_assistant_message": r#"{"title":"A normal JSON reply"}"#,
            "stop_hook_active": false
        }),
        received_at: Some(db::iso_in(1)),
        truncated: false,
        run_id: Some(f.run_id.clone()),
    };

    let legacy_notify = HookBody {
        bot_id: f.bot_id.clone(),
        provider: "codex".into(),
        payload: json!({
            "type": "agent-turn-complete",
            "thread-id": session,
            "turn-id": native_turn,
            "input-messages": ["hello codex"],
            "last-assistant-message": "Late legacy reply"
        }),
        received_at: Some(db::iso_in(2)),
        truncated: false,
        run_id: Some(f.run_id.clone()),
    };

    process(&f.env.app, &new_stop).await.unwrap();

    let (status, nat_sess, nat_turn): (String, Option<String>, Option<String>) = sqlx::query_as(
        "SELECT status, native_session_id, native_turn_id FROM turns WHERE id = ?",
    )
    .bind(&f.turn_id)
    .fetch_one(&f.env.app.db)
    .await
    .unwrap();
    assert_eq!(status, "completed");
    assert_eq!(nat_sess.as_deref(), Some(session));
    assert_eq!(nat_turn.as_deref(), Some(native_turn));

    let total_turns: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM turns WHERE conversation_id = ?")
        .bind(&f.conv_id)
        .fetch_one(&f.env.app.db)
        .await
        .unwrap();
    assert_eq!(total_turns, 1, "不准產生額外 external turn");

    let msgs: Vec<(String, String)> = sqlx::query_as(
        "SELECT role, content FROM messages WHERE turn_id = ? AND role = 'assistant'",
    )
    .bind(&f.turn_id)
    .fetch_all(&f.env.app.db)
    .await
    .unwrap();
    assert_eq!(msgs.len(), 1, "剛好單一 assistant message");
    assert_eq!(msgs[0].1, r#"{"title":"A normal JSON reply"}"#);

    process(&f.env.app, &legacy_notify).await.unwrap();

    let (status2, total_turns2): (String, i64) = (
        sqlx::query_scalar("SELECT status FROM turns WHERE id = ?").bind(&f.turn_id).fetch_one(&f.env.app.db).await.unwrap(),
        sqlx::query_scalar("SELECT COUNT(*) FROM turns WHERE conversation_id = ?").bind(&f.conv_id).fetch_one(&f.env.app.db).await.unwrap(),
    );
    assert_eq!(status2, "completed");
    assert_eq!(total_turns2, 1);

    let msgs2: Vec<(String, String)> = sqlx::query_as(
        "SELECT role, content FROM messages WHERE turn_id = ? AND role = 'assistant'",
    )
    .bind(&f.turn_id)
    .fetch_all(&f.env.app.db)
    .await
    .unwrap();
    assert_eq!(msgs2.len(), 1, "重複 completion 不可產生第二個 assistant message");
    assert_eq!(msgs2[0].1, r#"{"title":"A normal JSON reply"}"#, "Stop 原回覆不可被覆蓋");
}
