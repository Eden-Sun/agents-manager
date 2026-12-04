//! #2289：啟動撞名（herdr 說 agent 名字還被占著）。占用者是這顆 bot 自己還活著的舊行程、證據對得上就接回去；對不上就失敗，占用者不動。
use crate::lifecycle::*;
use crate::lifecycle::start::*;
use crate::lifecycle_tests::prelude::*;
use crate::testing::{self as tt, Fault};

fn occupy(env: &tt::Env, name: &str, pane: &str, terminal: &str, kind: &str, session: &str) {
    env.herdr.set_agent(name, pane, true);
    for agent in env.herdr.agents.lock().unwrap().iter_mut() {
        if agent.get("pane_id").and_then(Value::as_str) == Some(pane) {
            agent["terminal_id"] = json!(terminal);
            agent["agent"] = json!(kind);
            agent["agent_session"] = json!({"agent": kind, "kind": "id", "value": session});
        }
    }
}

async fn ended_run(app: &Arc<App>, bot: &db::Bot, pane: &str, terminal: &str, session: &str, name: &str, effort: Option<&str>) -> String {
    let run = tt::fake_run(app, &bot.id).await;
    sqlx::query("UPDATE runs SET state='exited', ended_at=?, pane_id=?, terminal_id=?, native_session_id=?, agent_name=?, runtime_effort=? WHERE id=?")
        .bind(db::now()).bind(pane).bind(terminal).bind(session).bind(name).bind(effort).bind(&run)
        .execute(app.db()).await.unwrap();
    run
}

#[tokio::test]
async fn a_start_that_hits_its_own_surviving_agent_reattaches_to_it() {
    let env = tt::env().await;
    let app = env.app.clone();
    let bot = tt::claude_bot(&app, &env.project_id, "alfa").await;
    let name = db::agent_name_for_bot(app.db(), &bot).await.unwrap();
    occupy(&env, &name, "pane-alive", "term-1", "claude", "child-session");
    ended_run(&app, &bot, "pane-alive", "term-1", "parent-session", &name, None).await;
    env.herdr.fail_next("agent.start", Fault::RefuseWith("agent_name_taken"));

    start_bot(&app, &bot.id).await.expect("撞名的占用者是自己的舊行程：接回去");

    let run = db::active_run(app.db(), &bot.id).await.unwrap().expect("接回後有一顆進行中的 run");
    assert_eq!(run.state, "running");
    assert_eq!(run.pane_id.as_deref(), Some("pane-alive"));
    assert_eq!(run.terminal_id.as_deref(), Some("term-1"));
    assert_eq!(run.native_session_id.as_deref(), Some("parent-session"), "session 用舊 run 記的，不用 herdr 的");
    assert_eq!(env.herdr.calls_to("agent.start").len(), 1, "不再開第二顆");
    let closed: Vec<Value> = env.herdr.calls_to("pane.close");
    assert!(!closed.is_empty(), "剛開的空 pane 要關掉");
    assert!(closed.iter().all(|p| p["pane_id"] != "pane-alive"), "占用者不能被關：{closed:?}");
}

#[tokio::test]
async fn a_name_taken_by_an_agent_on_another_terminal_fails_and_leaves_it_alone() {
    let env = tt::env().await;
    let app = env.app.clone();
    let bot = tt::claude_bot(&app, &env.project_id, "alfa").await;
    let name = db::agent_name_for_bot(app.db(), &bot).await.unwrap();
    occupy(&env, &name, "pane-other", "term-9", "claude", "x-session");
    ended_run(&app, &bot, "pane-alive", "term-1", "parent-session", &name, None).await;
    env.herdr.fail_next("agent.start", Fault::RefuseWith("agent_name_taken"));

    let err = start_bot(&app, &bot.id).await.expect_err("終端對不上：證據不足，失敗");
    assert!(format!("{err:?}").contains("pane-other"), "錯誤要講清楚是哪個 pane 占著：{err:?}");
    assert!(env.herdr.calls_to("pane.close").iter().all(|p| p["pane_id"] != "pane-other"), "占用者不能被關");
    assert!(env.herdr.agents.lock().unwrap().iter().any(|a| a["pane_id"] == "pane-other"), "占用者還在");
}

#[tokio::test]
async fn a_changed_setting_is_not_silently_reattached_to_the_old_process() {
    let env = tt::env().await;
    let app = env.app.clone();
    let bot = tt::claude_bot(&app, &env.project_id, "alfa").await;
    let name = db::agent_name_for_bot(app.db(), &bot).await.unwrap();
    occupy(&env, &name, "pane-alive", "term-1", "claude", "child-session");
    ended_run(&app, &bot, "pane-alive", "term-1", "parent-session", &name, Some("max")).await;
    env.herdr.fail_next("agent.start", Fault::RefuseWith("agent_name_taken"));

    start_bot(&app, &bot.id).await.expect_err("設定有變（effort 不同）：不接回舊行程");
    assert!(env.herdr.calls_to("pane.close").iter().all(|p| p["pane_id"] != "pane-alive"));
}

/// 撞名接回、排隊訊息送進占用者 pane 為止（不含 hook）。
async fn reattached_with_a_queued_message(kind: &str, session: &str) -> (tt::Env, Arc<App>, db::Bot, String, String) {
    let env = tt::env().await;
    let app = env.app.clone();
    let bot = tt::claude_bot(&app, &env.project_id, &format!("re-{kind}")).await;
    sqlx::query("UPDATE bots SET kind=? WHERE id=?").bind(kind).bind(&bot.id).execute(app.db()).await.unwrap();
    let bot = db::bot(app.db(), &bot.id).await.unwrap().unwrap();
    let name = db::agent_name_for_bot(app.db(), &bot).await.unwrap();
    occupy(&env, &name, "pane-alive", "term-1", kind, session);
    let old = ended_run(&app, &bot, "pane-alive", "term-1", session, &name, None).await;
    let queued = crate::lifecycle::run_state::a_turn(&app, &bot.id, None, "queued").await;
    sqlx::query("UPDATE turns SET prompt_text = '排隊的訊息' WHERE id = ?").bind(&queued).execute(app.db()).await.unwrap();
    env.herdr.fail_next("agent.start", Fault::RefuseWith("agent_name_taken"));
    if kind == "claude" {
        env.herdr.set_screen("pane-alive", "▐▛███▛█   Claude Code v2.1.336\n▝▜██████▀  Haiku 5.5 with low effort · Claude Max\n\n────────────────────────────────────────────────────────────\n❯ \n────────────────────────────────────────────────────────────\n  ? for shortcuts\n");
    }

    start_bot_with(&app, &bot.id, StartOpts { resume_native: true, ..Default::default() }).await.expect("撞名的占用者是自己的舊行程：接回去");
    if kind == "claude" {
        let r = db::active_run(app.db(), &bot.id).await.unwrap().expect("接回後有進行中的 run");
        db::set_pane_typed(app.db(), &r.id).await.unwrap();
        env.herdr.live_pane("pane-alive", tt::LivePane { width: Some(120), ..Default::default() });
        sqlx::query("UPDATE runs SET agent_status = 'idle' WHERE id = ?").bind(&r.id).execute(app.db()).await.unwrap();
    }
    crate::lifecycle::queue::flush_queued_locked(&app, &bot.id).await.unwrap();
    (env, app, bot, old, queued)
}

fn sent_to_pane(env: &tt::Env, pane: &str, text: &str) -> bool {
    ["pane.send_text", "agent.prompt"]
        .iter()
        .flat_map(|m| env.herdr.calls_to(m))
        .any(|p| p.to_string().contains(pane) && p.to_string().contains(text))
}

async fn turn_status(app: &Arc<App>, turn: &str) -> String {
    sqlx::query_scalar("SELECT status FROM turns WHERE id = ?").bind(turn).fetch_one(app.db()).await.unwrap()
}

#[tokio::test]
async fn a_reattached_claude_run_sends_the_queued_message_and_its_old_runs_stop_completes_it() {
    let (env, app, bot, old, queued) = reattached_with_a_queued_message("claude", "old-sess").await;
    assert!(sent_to_pane(&env, "pane-alive", "排隊的訊息"), "排隊訊息要送進占用者 pane：{:?}", env.herdr.methods());
    let stop = crate::hookrecv::HookBody {
        bot_id: bot.id.clone(),
        provider: "claude".into(),
        payload: json!({"hook_event_name": "Stop", "session_id": "old-sess", "last_assistant_message": "好"}),
        received_at: None,
        truncated: false,
        run_id: Some(old),
    };
    crate::hookrecv::process(&app, &stop).await.unwrap();
    assert_eq!(turn_status(&app, &queued).await, "completed", "舊 run id 的 Stop 要被接受，回合才會完成");
}

#[tokio::test]
async fn a_reattached_agy_run_sends_the_queued_message_and_its_old_runs_stop_completes_it() {
    let (env, app, bot, old, queued) = reattached_with_a_queued_message("agy", "old-conv").await;
    assert!(sent_to_pane(&env, "pane-alive", "排隊的訊息"), "排隊訊息要送進占用者 pane：{:?}", env.herdr.methods());
    let stop = crate::hookrecv::HookBody {
        bot_id: bot.id.clone(),
        provider: "agy".into(),
        payload: json!({"hookEventName": "Stop", "conversationId": "old-conv", "fullyIdle": true, "terminationReason": "NO_TOOL_CALL", "lastAssistantMessage": "好", "lastUserMessage": "排隊的訊息"}),
        received_at: None,
        truncated: false,
        run_id: Some(old),
    };
    crate::hookrecv::process(&app, &stop).await.unwrap();
    assert_eq!(turn_status(&app, &queued).await, "completed", "舊 run id 的 Stop 要被接受，回合才會完成");
}
