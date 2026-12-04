//! #2289：最新一筆 run 是失敗的啟動（沒有終端、沒有 session）時，對帳改用這顆 bot 最近一筆有終端的 run 來認領還活著的 pane。
use crate::{db, testing as tt};

#[tokio::test]
async fn reconcile_reclaims_the_live_pane_of_the_last_run_that_had_a_terminal_after_a_failed_start() {
    let env = tt::env().await;
    let app = env.app.clone();
    let bot = tt::claude_bot(&app, &env.project_id, "alfa").await;
    let name = db::agent_name_for_bot(&app.db, &bot).await.unwrap();

    let old = tt::fake_run(&app, &bot.id).await;
    sqlx::query("UPDATE runs SET state='exited', ended_at=?, pane_id='pane-alive', terminal_id='term-1', native_session_id='sess-old', agent_name=? WHERE id=?")
        .bind(db::now()).bind(&name).bind(&old).execute(&app.db).await.unwrap();
    env.herdr.set_agent(&name, "pane-alive", true);
    for agent in env.herdr.agents.lock().unwrap().iter_mut() {
        agent["terminal_id"] = serde_json::json!("term-1");
        agent["agent_session"] = serde_json::json!({"agent": "claude", "kind": "id", "value": "child-session"});
    }

    let failed = tt::fake_run(&app, &bot.id).await;
    sqlx::query("UPDATE runs SET state='exited', ended_at=?, pane_id='pane-fresh', agent_name=? WHERE id=?")
        .bind(db::now()).bind(&name).bind(&failed).execute(&app.db).await.unwrap();

    super::reconcile_host(&env.app, crate::config::LOCAL_HOST).await.unwrap();

    let active = db::active_run(&app.db, &bot.id).await.unwrap().expect("對帳要接回還活著的 pane，不能把 bot 當成沒有 agent");
    assert_eq!(active.pane_id.as_deref(), Some("pane-alive"));
}
