#![allow(unused_imports)]
mod nr_target_tests {
    use crate::lifecycle::dead_panes::*;
    use crate::lifecycle::*;
    use crate::lifecycle_tests::prelude::*;
    use crate::testing as tt;

    async fn fixture() -> (tt::Env, db::Bot, db::Run) {
        let env = tt::env().await;
        let bot = tt::claude_bot(&env.app, &env.project_id, "old-name").await;
        let id = tt::fake_run(&env.app, &bot.id).await;
        let run = db::run(&env.app.db, &id).await.unwrap().unwrap();
        (env, bot, run)
    }

    #[tokio::test]
    async fn nr_target_is_the_pane_even_after_names_change_or_are_reused() {
        let (env, mut bot, mut run) = fixture().await;
        let pane = run.pane_id.clone().unwrap();
        env.herdr.set_agent("renamed", &pane, true);
        env.herdr.set_agent("agent", "foreign-pane", true);
        bot.name = "new-display-name".into();
        assert_eq!(db::run_target(&run, &bot), pane);
        run.agent_name = None;
        assert_eq!(db::run_target(&run, &bot), pane);
        run.pane_id = None;
        assert!(db::run_target(&run, &bot).is_empty(), "missing ID must never fall back to a name");
    }

    #[tokio::test]
    async fn nr_target_rename_without_session_evidence_does_not_retire_the_run() {
        let (env, _, run) = fixture().await;
        env.herdr.set_agent("renamed", run.pane_id.as_deref().unwrap(), false);
        assert!(!pane_gone(&env.app, &run).await);
        assert!(sweep(&env.app).await.is_empty());
    }

    #[tokio::test]
    async fn nr_target_old_name_elsewhere_does_not_redirect_keys_or_delivery() {
        let (env, bot, mut run) = fixture().await;
        let pane = run.pane_id.as_deref().unwrap();
        env.herdr.set_agent("agent", "foreign-pane", true);
        env.herdr.set_agent("renamed", pane, true);
        run.native_session_id = Some("sess-1".into());
        let client = client_for_run(&env.app, &run).await.unwrap();
        assert!(!pane_target_stale(&client, &run).await);
        crate::lifecycle::slash::send_keys(&env.app, &bot.id, vec!["esc".into()], None).await.unwrap();
        assert_eq!(env.herdr.calls_to("agent.send_keys")[0]["target"], pane);
        let plan = crate::lifecycle::delivery::plan_delivery(&env.app, &client, &run, &bot, "hello", false, false).await.unwrap();
        match plan {
            Ok(crate::lifecycle::delivery::Plan::AgentPrompt { target }) => assert_eq!(target, pane),
            _ => panic!("bound original pane must remain the delivery target"),
        }
    }

    #[tokio::test]
    async fn nr_target_missing_pane_sends_no_keys() {
        let (env, bot, run) = fixture().await;
        env.herdr.set_agent("old-name", "foreign-pane", true);
        sqlx::query("UPDATE runs SET pane_id=NULL WHERE id=?")
            .bind(&run.id).execute(&env.app.db).await.unwrap();
        assert!(crate::lifecycle::slash::send_keys(&env.app, &bot.id, vec!["esc".into()], None).await.is_err());
        assert!(env.herdr.calls_to("agent.send_keys").is_empty());
    }

    #[tokio::test]
    async fn nr_target_moved_native_session_is_stale_but_not_dead() {
        let (env, _, mut run) = fixture().await;
        env.herdr.set_agent("agent", run.pane_id.as_deref().unwrap(), true);
        env.herdr.set_unnamed_agent("moved-pane", Some("original-session"));
        run.native_session_id = Some("original-session".into());
        let client = client_for_run(&env.app, &run).await.unwrap();
        assert!(pane_target_stale(&client, &run).await);
        assert!(!pane_id_reused(&client, &run).await);
    }

    #[tokio::test]
    async fn nr_target_native_session_moved_out_of_an_empty_pane_blocks_keys() {
        let (env, _, mut run) = fixture().await;
        env.herdr.set_unnamed_agent("moved-pane", Some("original-session"));
        run.native_session_id = Some("original-session".into());
        let client = client_for_run(&env.app, &run).await.unwrap();
        assert!(pane_target_stale(&client, &run).await);
    }

    #[tokio::test]
    async fn nr_target_same_name_cannot_hide_a_different_native_session() {
        let (env, bot, mut run) = fixture().await;
        env.herdr.set_agent("agent", run.pane_id.as_deref().unwrap(), true);
        run.native_session_id = Some("original-session".into());
        sqlx::query("UPDATE runs SET native_session_id=? WHERE id=?")
            .bind(&run.native_session_id).bind(&run.id).execute(&env.app.db).await.unwrap();
        let client = client_for_run(&env.app, &run).await.unwrap();
        assert!(pane_target_stale(&client, &run).await);
        assert!(pane_id_reused(&client, &run).await);
        assert!(crate::lifecycle::slash::send_keys(&env.app, &bot.id, vec!["esc".into()], None).await.is_err());
        assert!(crate::lifecycle::stop::stop_bot(&env.app, &bot.id).await.is_err());
        assert_eq!(db::run(&env.app.db, &run.id).await.unwrap().unwrap().state, "running");
        let aborted = crate::lifecycle::stop::abort_turns(&env.app, &bot.id).await.unwrap();
        assert_eq!(aborted["keys_sent"], false);
        assert!(env.herdr.calls_to("agent.send_keys").is_empty());
        let plan = crate::lifecycle::delivery::plan_delivery(&env.app, &client, &run, &bot, "hello", false, false).await.unwrap();
        assert!(plan.is_err(), "a bound but foreign session must not receive agent.prompt");
    }

    /// #2289：herdr 上這顆 pane 的 agent，名字與終端都和 run 記的相同（session 被子代理換成別的對話 id）＝同一顆。
    fn bind_run_identity(env: &tt::Env, run: &db::Run, terminal: &str, name: Option<&str>) {
        for agent in env.herdr.agents.lock().unwrap().iter_mut() {
            if agent.get("pane_id").and_then(Value::as_str) == run.pane_id.as_deref() {
                agent["terminal_id"] = json!(terminal);
                agent["name"] = name.map(|n| json!(n)).unwrap_or(Value::Null);
            }
        }
    }

    async fn run_with_identity(env: &tt::Env, run: &db::Run, terminal: &str, name: &str, session: &str) -> db::Run {
        sqlx::query("UPDATE runs SET terminal_id=?, agent_name=?, native_session_id=? WHERE id=?")
            .bind(terminal).bind(name).bind(session).bind(&run.id).execute(&env.app.db).await.unwrap();
        db::run(&env.app.db, &run.id).await.unwrap().unwrap()
    }

    #[tokio::test]
    async fn same_terminal_and_name_with_a_child_session_is_the_same_agent() {
        let (env, _, run) = fixture().await;
        let pane = run.pane_id.clone().unwrap();
        env.herdr.set_agent("agent-name", &pane, true);
        bind_run_identity(&env, &run, "term-1", Some("agent-name"));
        let run = run_with_identity(&env, &run, "term-1", "agent-name", "parent-session").await;
        let client = client_for_run(&env.app, &run).await.unwrap();
        assert!(!pane_id_reused(&client, &run).await, "子代理把 session 換成別的 id，名字與終端都相同：還是同一顆");
        assert!(!pane_target_stale(&client, &run).await);
        assert!(!pane_gone(&env.app, &run).await);
        assert!(sweep(&env.app).await.is_empty(), "不能把還活著的 run 收成 exited");
        crate::lifecycle::slash::send_keys(&env.app, &run.bot_id, vec!["esc".into()], None).await.unwrap();
    }

    #[tokio::test]
    async fn terminal_or_name_that_does_not_match_still_counts_as_a_different_agent() {
        let (env, _, run) = fixture().await;
        let pane = run.pane_id.clone().unwrap();
        let client = client_for_run(&env.app, &run).await.unwrap();
        for (terminal, name) in [("term-1", None), ("term-1", Some("other-name")), ("term-2", Some("agent-name"))] {
            env.herdr.set_agent("agent-name", &pane, true);
            bind_run_identity(&env, &run, terminal, name);
            let run = run_with_identity(&env, &run, "term-1", "agent-name", "parent-session").await;
            assert!(pane_id_reused(&client, &run).await, "終端 {terminal}、名字 {name:?} 對不上：照舊判成換人");
        }
    }

    #[tokio::test]
    async fn a_pane_that_is_really_gone_is_still_gone() {
        let (env, _, run) = fixture().await;
        let run = run_with_identity(&env, &run, "term-1", "agent-name", "parent-session").await;
        assert!(pane_gone(&env.app, &run).await);
    }
}
