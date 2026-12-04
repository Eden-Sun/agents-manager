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
