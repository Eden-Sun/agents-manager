#![allow(unused_imports)]
//! #1862 L2-1：從 am-lifecycle 搬來、需要真 daemon App／DB 的測試。

mod tests {
    use crate::lifecycle::claude_resume_menu::test_seams::*;
    use crate::lifecycle_tests::prelude::*;
    use crate::lifecycle::claude_resume_menu::*;
    use crate::testing as tt;
    use crate::testing::LivePane;
    use crate::tui_prompts::{cold_resume_choice, ResumeChoice};
    const ACTUAL: &str = include_str!("../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.304-cold-resume.txt");
    const SYNTHETIC: &str = include_str!("../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.304-cold-resume-unsent-synthetic.txt");
    const SUMMARY: &str = include_str!("../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.341-cold-resume-summary.txt");
    fn synthetic_on_resume() -> String {
        let moved = SYNTHETIC.replace(
            "    Resume\n  ❯ Start a new conversation",
            "  ❯ Resume\n    Start a new conversation",
        );
        assert_ne!(moved, SYNTHETIC);
        assert_eq!(cold_resume_choice(&moved), Some(ResumeChoice::Resume));
        moved
    }
    fn zero_revision(env: &tt::Env, run: &db::Run) {
        env.herdr
            .live
            .lock()
            .unwrap()
            .get_mut(run.pane_id.as_deref().unwrap())
            .unwrap()
            .zero_revision = true;
    }
    async fn fixture(menu: Option<&str>) -> (tt::Env, db::Bot, db::Run, std::path::PathBuf) {
        let env = tt::env().await;
        let bot = tt::claude_bot(&env.app, &env.project_id, "resume-menu").await;
        let id = tt::fake_run(&env.app, &bot.id).await;
        let log = tt::trusted_transcript(&env.app, &bot.id, &env.dir, "resume-menu.jsonl").await;
        std::fs::write(&log, "").unwrap();
        sqlx::query("UPDATE runs SET native_session_id='sess-1', resume_session_id='sess-1', transcript_path=? WHERE id=?")
            .bind(log.to_str().unwrap()).bind(&id).execute(&env.app.db).await.unwrap();
        let bot = db::bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        let run = db::run(&env.app.db, &id).await.unwrap().unwrap();
        let pane = run.pane_id.as_deref().unwrap();
        env.herdr.set_agent("agent", pane, true);
        env.herdr.live_pane(
            pane,
            LivePane {
                cold_resume_menu: menu.map(str::to_string),
                transcript_file: Some(log.clone()),
                no_spinner: true,
                width: Some(120),
                ..Default::default()
            },
        );
        (env, bot, run, log)
    }
    async fn pending_at(env: &tt::Env, run: &db::Run, at: std::time::Instant) -> anyhow::Result<bool> {
        let client = crate::lifecycle::client_for_run(&env.app, run).await.unwrap();
        accept_on_body_at(&env.app, run, &client, Some(at)).await
    }
    async fn keep_observing_pending(env: &tt::Env, run: &db::Run, from: std::time::Instant, through_secs: u64) {
        let mut elapsed = 10;
        while elapsed < through_secs {
            assert_eq!(pending_at(env, run, from + Duration::from_secs(elapsed)).await.unwrap_err().to_string(), PENDING);
            elapsed += 10;
        }
        assert_eq!(pending_at(env, run, from + Duration::from_secs(through_secs)).await.unwrap_err().to_string(), PENDING);
    }
    async fn alert_count(env: &tt::Env, run: &db::Run) -> i64 {
        sqlx::query_scalar("SELECT COUNT(*) FROM supervisor_inbox WHERE event_key=? AND kind='ops_alert'")
            .bind(format!("ops_alert:daemon:claude_cold_resume_stuck:{}", run.id))
            .fetch_one(&env.app.db)
            .await
            .unwrap()
    }
    #[tokio::test]
    async fn cold_resume_start_handles_actual_menu_before_ready_and_keeps_sessionstart_identity() {
        let (env, bot, run, _) = fixture(Some(ACTUAL)).await;
        sqlx::query("UPDATE runs SET state='starting' WHERE id=?")
            .bind(&run.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        assert_eq!(
            after_start(&env.app, "claude", &run.id, AgentStatus::Idle, None).await,
            AgentStatus::Idle
        );
        let keys = env.herdr.calls_to("pane.send_keys");
        assert_eq!(keys.len(), 1);
        assert_eq!(keys[0]["keys"], json!(["enter"]));
        assert!(
            env.herdr.calls_to("pane.send_text").is_empty(),
            "警告關閉前不能打字"
        );
        let current = db::run(&env.app.db, &run.id).await.unwrap().unwrap();
        assert!(
            current.resume_outcome.is_none(),
            "按 Resume 不等於 SessionStart 已驗證"
        );
        crate::hookrecv::consume_resume_session(&env.app, &bot, &current, Some("sess-1"))
            .await
            .unwrap();
        let verified = db::run(&env.app.db, &run.id).await.unwrap().unwrap();
        assert_eq!(verified.native_session_id.as_deref(), Some("sess-1"));
        assert_eq!(verified.resume_outcome.as_deref(), Some("verified"));
        assert!(
            !crate::lifecycle::resume_nudge::wants_nudge("claude", true, None),
            "閒置收起不補續行提示"
        );
    }
    #[tokio::test]
    async fn cold_resume_start_does_not_trust_the_empty_frame_before_the_warning() {
        let (env, _, run, _) = fixture(None).await;
        let live = env.herdr.live.clone();
        let pane = run.pane_id.clone().unwrap();
        let changed = pane.clone();
        crate::race_point::arm(
            "cold_resume_start_empty_frame",
            &run.id,
            move || async move {
                live.lock()
                    .unwrap()
                    .get_mut(&changed)
                    .unwrap()
                    .cold_resume_menu = Some(ACTUAL.to_string());
            },
        );
        assert_eq!(
            after_start(&env.app, "claude", &run.id, AgentStatus::Idle, None).await,
            AgentStatus::Idle
        );
        assert!(env.herdr.pane(&pane).unwrap().cold_resume_menu.is_none());
        assert_eq!(env.herdr.calls_to("pane.send_keys").len(), 1);
    }
    #[tokio::test]
    async fn cold_resume_synthetic_delivery_preserves_and_proves_the_unsent_message_once() {
        let (env, bot, run, log) = fixture(None).await;
        let pane = run.pane_id.as_deref().unwrap();
        env.herdr
            .live
            .lock()
            .unwrap()
            .get_mut(pane)
            .unwrap()
            .cold_resume_on_submit = Some(synthetic_on_resume());
        let client = crate::lifecycle::client_for_run(&env.app, &run).await.unwrap();
        let out = crate::lifecycle::delivery::deliver_prompt(
            &env.app,
            &client,
            &run,
            &bot,
            "keep this exact message",
            false,
            false,
        )
        .await
        .unwrap();
        assert_eq!(out, crate::lifecycle::delivery::Delivered::Submitted);
        let content = std::fs::read_to_string(log).unwrap();
        assert_eq!(content.lines().count(), 1, "原訊息只送一次");
        assert!(content.contains("keep this exact message"));
        assert_eq!(
            env.herdr.calls_to("pane.send_text").len(),
            1,
            "不能把保留在框裡的訊息重貼一次"
        );
        let keys: Vec<_> = env
            .herdr
            .calls_to("pane.send_keys")
            .into_iter()
            .map(|p| {
                serde_json::Value::Array(
                    p["keys"]
                        .as_array()
                        .unwrap()
                        .iter()
                        .map(|k| json!(k.as_str().unwrap().to_ascii_lowercase()))
                        .collect(),
                )
            })
            .collect();
        assert_eq!(
            keys,
            vec![
                json!(["enter"]),
                json!(["enter"]),
                json!(["enter"])
            ]
        );
        assert_eq!(
            db::run(&env.app.db, &run.id)
                .await
                .unwrap()
                .unwrap()
                .native_session_id
                .as_deref(),
            Some("sess-1")
        );
    }
    #[tokio::test]
    async fn cold_resume_actual_preflight_accepts_before_typing_and_respects_same_session() {
        let (env, bot, run, _) = fixture(Some(ACTUAL)).await;
        let client = crate::lifecycle::client_for_run(&env.app, &run).await.unwrap();
        let out = crate::lifecycle::delivery::deliver_prompt(
            &env.app,
            &client,
            &run,
            &bot,
            "after resuming",
            true,
            false,
        )
        .await
        .unwrap();
        assert_eq!(out, crate::lifecycle::delivery::Delivered::Submitted);
        let calls = env.herdr.calls.lock().unwrap();
        let accept = calls
            .iter()
            .position(|(m, _)| m == "pane.send_keys")
            .unwrap();
        let paste = calls
            .iter()
            .position(|(m, _)| m == "pane.send_text")
            .unwrap();
        assert!(accept < paste);
    }
    #[tokio::test]
    async fn cold_resume_stale_run_never_sends_a_key() {
        let (env, _, run, _) = fixture(Some(ACTUAL)).await;
        let app = env.app.clone();
        let id = run.id.clone();
        crate::race_point::arm("cold_resume_before_key", &run.id, move || async move {
            sqlx::query("UPDATE runs SET state='exited' WHERE id=?")
                .bind(id)
                .execute(&app.db)
                .await
                .unwrap();
        });
        assert!(accept_if_shown(&env.app, &run).await.is_err());
        assert!(env.herdr.calls_to("pane.send_keys").is_empty());
    }
    #[tokio::test]
    async fn cold_resume_start_checks_the_menu_even_after_sessionstart_cleared_the_marker() {
        let (env, bot, run, _) = fixture(Some(ACTUAL)).await;
        crate::hookrecv::consume_resume_session(&env.app, &bot, &run, Some("sess-1"))
            .await
            .unwrap();
        assert_eq!(
            after_start(&env.app, "claude", &run.id, AgentStatus::Blocked, None).await,
            AgentStatus::Idle
        );
        assert_eq!(env.herdr.calls_to("pane.send_keys").len(), 1);
        let after = db::run(&env.app.db, &run.id).await.unwrap().unwrap();
        assert_eq!(after.native_session_id.as_deref(), Some("sess-1"));
        assert_eq!(after.resume_outcome.as_deref(), Some("verified"));
    }
    #[tokio::test]
    async fn cold_resume_synthetic_already_submitted_message_is_never_submitted_again() {
        let (env, bot, run, log) = fixture(None).await;
        let pane = run.pane_id.as_deref().unwrap();
        {
            let mut live = env.herdr.live.lock().unwrap();
            let p = live.get_mut(pane).unwrap();
            p.cold_resume_on_submit = Some(synthetic_on_resume());
            p.cold_resume_submit_on_accept = true;
        }
        let client = crate::lifecycle::client_for_run(&env.app, &run).await.unwrap();
        assert_eq!(
            crate::lifecycle::delivery::deliver_prompt(
                &env.app,
                &client,
                &run,
                &bot,
                "exactly once",
                false,
                false
            )
            .await
            .unwrap(),
            crate::lifecycle::delivery::Delivered::Submitted
        );
        assert_eq!(std::fs::read_to_string(log).unwrap().lines().count(), 1);
        assert_eq!(
            env.herdr.calls_to("pane.send_keys").len(),
            2,
            "送出、Resume；不能補第三顆送出鍵"
        );
    }
    #[tokio::test]
    async fn cold_resume_changed_host_generation_never_sends_a_key() {
        let (env, _, run, _) = fixture(Some(ACTUAL)).await;
        let conn = env.app.hosts.get(crate::config::LOCAL_HOST).await.unwrap();
        crate::race_point::arm("cold_resume_before_key", &run.id, move || async move {
            conn.bump_generation_for_test();
        });
        assert!(accept_if_shown(&env.app, &run).await.is_err());
        assert!(env.herdr.calls_to("pane.send_keys").is_empty());
    }
    #[tokio::test]
    async fn cold_resume_changed_screen_never_sends_a_key() {
        let (env, _, run, _) = fixture(Some(ACTUAL)).await;
        let live = env.herdr.live.clone();
        let pane = run.pane_id.clone().unwrap();
        crate::race_point::arm("cold_resume_before_key", &run.id, move || async move {
            let mut panes = live.lock().unwrap();
            let p = panes.get_mut(&pane).unwrap();
            p.cold_resume_menu = None;
            p.composer = vec!["a user's draft".to_string()];
        });
        assert!(accept_if_shown(&env.app, &run).await.is_err());
        assert!(env.herdr.calls_to("pane.send_keys").is_empty());
    }
    #[tokio::test]
    async fn cold_resume_late_actual_menu_is_resolved_before_the_blocked_prompt_admission() {
        let (env, bot, run, log) = fixture(Some(ACTUAL)).await;
        crate::hookrecv::consume_resume_session(&env.app, &bot, &run, Some("sess-1"))
            .await
            .unwrap();
        sqlx::query("UPDATE runs SET agent_status='blocked' WHERE id=?")
            .bind(&run.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        let out = crate::lifecycle::prompt::prompt_with(
            &env.app,
            &bot.id,
            "wake and continue",
            "cold-resume-web",
            &[],
        )
        .await
        .unwrap();
        assert_eq!(out.delivery, "ok");
        assert_eq!(std::fs::read_to_string(log).unwrap().lines().count(), 1);
        assert!(
            env.herdr.calls_to("agent.prompt").is_empty(),
            "驗證過的 resumed run 仍須確認送達"
        );
    }
    #[tokio::test]
    async fn cold_resume_synthetic_menu_during_paste_preserves_the_draft_without_repasting() {
        let (env, bot, run, log) = fixture(None).await;
        let pane = run.pane_id.as_deref().unwrap();
        env.herdr
            .live
            .lock()
            .unwrap()
            .get_mut(pane)
            .unwrap()
            .cold_resume_on_type = Some(synthetic_on_resume());
        let client = crate::lifecycle::client_for_run(&env.app, &run).await.unwrap();
        assert_eq!(
            crate::lifecycle::delivery::deliver_prompt(
                &env.app,
                &client,
                &run,
                &bot,
                "preserve the pasted draft",
                false,
                false
            )
            .await
            .unwrap(),
            crate::lifecycle::delivery::Delivered::Submitted
        );
        assert_eq!(std::fs::read_to_string(log).unwrap().lines().count(), 1);
        assert_eq!(env.herdr.calls_to("pane.send_text").len(), 1);
        assert_eq!(
            env.herdr.calls_to("pane.send_keys").len(),
            2,
            "Resume、送原訊息"
        );
    }
    #[tokio::test]
    async fn cold_resume_revision_only_redraw_is_not_screen_evidence_either_way() {
        let (env, bot, run, _) = fixture(Some(ACTUAL)).await;
        crate::hookrecv::consume_resume_session(&env.app, &bot, &run, Some("sess-1"))
            .await
            .unwrap();
        sqlx::query("UPDATE runs SET agent_status='blocked' WHERE id=?")
            .bind(&run.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        let live = env.herdr.live.clone();
        let pane = run.pane_id.clone().unwrap();
        crate::race_point::arm("cold_resume_before_key", &run.id, move || async move {
            live.lock().unwrap().get_mut(&pane).unwrap().revision += 2;
        });
        let out = crate::lifecycle::prompt::prompt_with(&env.app, &bot.id, "retry safely", "cold-resume-race", &[])
            .await
            .unwrap();
        assert_eq!(out.delivery, "ok");
        assert_eq!(env.herdr.calls_to("pane.send_keys").len(), 2, "Resume、送原訊息");
    }
    #[tokio::test]
    async fn cold_resume_blocked_menu_race_is_retryable_not_a_question_for_the_user() {
        let (env, bot, run, _) = fixture(Some(ACTUAL)).await;
        crate::hookrecv::consume_resume_session(&env.app, &bot, &run, Some("sess-1"))
            .await
            .unwrap();
        sqlx::query("UPDATE runs SET agent_status='blocked' WHERE id=?")
            .bind(&run.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        let live = env.herdr.live.clone();
        let pane = run.pane_id.clone().unwrap();
        crate::race_point::arm("cold_resume_before_key", &run.id, move || async move {
            live.lock().unwrap().get_mut(&pane).unwrap().cold_resume_menu =
                Some(ACTUAL.replace("about 10%", "about 11%"));
        });
        match crate::lifecycle::prompt::prompt_with(
            &env.app,
            &bot.id,
            "retry safely",
            "cold-resume-race",
            &[],
        )
        .await
        .unwrap_err()
        {
            LcError::Conflict(body) => {
                assert_eq!(body["reason"], PENDING);
                assert_eq!(body["retryable"], true);
            }
            other => panic!("{other:?}"),
        }
        assert!(env.herdr.calls_to("pane.send_keys").is_empty());
        assert!(env.herdr.calls_to("pane.send_text").is_empty());
    }
    #[tokio::test]
    async fn cold_resume_accepts_when_herdr_reports_revision_zero() {
        let (env, _, run, _) = fixture(Some(ACTUAL)).await;
        zero_revision(&env, &run);
        let pane = run.pane_id.clone().unwrap();
        assert!(accept_if_shown(&env.app, &run).await.unwrap());
        let keys = env.herdr.calls_to("pane.send_keys");
        assert_eq!(keys.len(), 1);
        assert_eq!(keys[0]["keys"], json!(["enter"]));
        assert!(env.herdr.pane(&pane).unwrap().cold_resume_menu.is_none());
    }
    #[tokio::test]
    async fn cold_resume_start_accepts_when_herdr_reports_revision_zero() {
        let (env, _, run, _) = fixture(Some(ACTUAL)).await;
        zero_revision(&env, &run);
        assert_eq!(
            after_start(&env.app, "claude", &run.id, AgentStatus::Idle, None).await,
            AgentStatus::Idle
        );
        assert_eq!(env.herdr.calls_to("pane.send_keys").len(), 1);
    }
    #[tokio::test]
    async fn cold_resume_revision_zero_with_changed_text_between_reads_never_sends_a_key() {
        let (env, _, run, _) = fixture(Some(ACTUAL)).await;
        zero_revision(&env, &run);
        let live = env.herdr.live.clone();
        let pane = run.pane_id.clone().unwrap();
        crate::race_point::arm("cold_resume_before_key", &run.id, move || async move {
            live.lock().unwrap().get_mut(&pane).unwrap().cold_resume_menu =
                Some(ACTUAL.replace("2h and is 1m tokens", "3h and is 1m tokens"));
        });
        assert!(accept_if_shown(&env.app, &run).await.is_err());
        assert!(env.herdr.calls_to("pane.send_keys").is_empty());
    }
    #[tokio::test]
    async fn cold_resume_cursor_not_on_resume_never_sends_a_key_or_moves_the_cursor() {
        let unfocused = ACTUAL.replace("  ❯ 1. Resume", "    1. Resume");
        assert_ne!(unfocused, ACTUAL);
        for (name, menu) in [("on_new", SYNTHETIC.to_string()), ("unfocused", unfocused)] {
            let (env, _, run, _) = fixture(Some(&menu)).await;
            let pane = run.pane_id.clone().unwrap();
            let err = accept_if_shown(&env.app, &run).await.unwrap_err();
            assert_eq!(err.to_string(), PENDING, "{name}");
            assert!(env.herdr.calls_to("pane.send_keys").is_empty(), "{name}");
            assert_eq!(env.herdr.pane(&pane).unwrap().cold_resume_menu.as_deref(), Some(menu.as_str()), "{name}");
        }
    }
    #[tokio::test]
    async fn cold_resume_summary_start_moves_down_twice_to_dont_ask_again() {
        let (env, _, run, _) = fixture(Some(SUMMARY)).await;
        sqlx::query("UPDATE runs SET state='starting' WHERE id=?")
            .bind(&run.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        assert_eq!(
            after_start(&env.app, "claude", &run.id, AgentStatus::Blocked, None).await,
            AgentStatus::Idle
        );
        let keys: Vec<_> = env.herdr.calls_to("pane.send_keys").into_iter().map(|p| p["keys"].clone()).collect();
        assert_eq!(keys, vec![json!(["down"]), json!(["down"]), json!(["enter"])]);
        let pane = run.pane_id.clone().unwrap();
        assert!(env.herdr.pane(&pane).unwrap().cold_resume_menu.is_none());
    }
    #[tokio::test]
    async fn cold_resume_summary_on_second_option_moves_once() {
        let on_second = SUMMARY
            .replace("❯ 1. Resume from summary", "  1. Resume from summary")
            .replace("  2. Resume full session as-is", "❯ 2. Resume full session as-is");
        assert_ne!(on_second, SUMMARY);
        assert_eq!(cold_resume_choice(&on_second), Some(ResumeChoice::SummaryPrompt(2)));
        let (env, _, run, _) = fixture(Some(&on_second)).await;
        assert!(accept_if_shown(&env.app, &run).await.unwrap());
        let keys: Vec<_> = env.herdr.calls_to("pane.send_keys").into_iter().map(|p| p["keys"].clone()).collect();
        assert_eq!(keys, vec![json!(["down"]), json!(["enter"])]);
    }
    #[tokio::test]
    async fn cold_resume_summary_unfocused_never_sends_a_key() {
        let unfocused = SUMMARY.replace("❯ 1. Resume from summary", "  1. Resume from summary");
        assert_ne!(unfocused, SUMMARY);
        assert_eq!(cold_resume_choice(&unfocused), Some(ResumeChoice::SummaryPrompt(0)));
        let (env, _, run, _) = fixture(Some(&unfocused)).await;
        let pane = run.pane_id.clone().unwrap();
        let err = accept_if_shown(&env.app, &run).await.unwrap_err();
        assert_eq!(err.to_string(), PENDING);
        assert!(env.herdr.calls_to("pane.send_keys").is_empty());
        assert_eq!(env.herdr.pane(&pane).unwrap().cold_resume_menu.as_deref(), Some(unfocused.as_str()));
    }
    #[tokio::test]
    async fn cold_resume_alert_waits_sixty_seconds_dedupes_and_omits_screen_and_session() {
        let (env, _, run, _) = fixture(Some(SYNTHETIC)).await;
        let t0 = std::time::Instant::now();
        assert_eq!(pending_at(&env, &run, t0).await.unwrap_err().to_string(), PENDING);
        keep_observing_pending(&env, &run, t0, 59).await;
        assert_eq!(alert_count(&env, &run).await, 0, "短暫 pending 不通知");

        assert_eq!(pending_at(&env, &run, t0 + PENDING_ALERT_AFTER).await.unwrap_err().to_string(), PENDING);
        assert_eq!(pending_at(&env, &run, t0 + PENDING_ALERT_AFTER + Duration::from_secs(1)).await.unwrap_err().to_string(), PENDING);
        assert_eq!(alert_count(&env, &run).await, 1, "同一 run 重試只入列一次");
        crate::supervisor::roles::classify(&env.app.db).await.unwrap();
        let (role, wake, payload): (String, i64, String) = sqlx::query_as(
            "SELECT role, wake, payload_json FROM supervisor_inbox WHERE event_key=?",
        )
        .bind(format!("ops_alert:daemon:claude_cold_resume_stuck:{}", run.id))
        .fetch_one(&env.app.db)
        .await
        .unwrap();
        assert_eq!((role.as_str(), wake), ("patrol", 1), "一般 bot 的 alert 預設給巡檢");
        assert!(!payload.contains("sess-1"));
        assert!(!payload.contains("Resume this conversation?"));
        assert!(!payload.contains(SYNTHETIC));
        assert!(env.herdr.calls_to("pane.send_keys").is_empty());
    }
    #[tokio::test]
    async fn cold_resume_alert_timer_resets_when_menu_disappears() {
        let (env, _, run, _) = fixture(Some(SYNTHETIC)).await;
        let t0 = std::time::Instant::now();
        assert!(pending_at(&env, &run, t0).await.is_err());
        {
            let mut live = env.herdr.live.lock().unwrap();
            live.get_mut(run.pane_id.as_deref().unwrap()).unwrap().cold_resume_menu = None;
        }
        assert!(!pending_at(&env, &run, t0 + Duration::from_secs(30)).await.unwrap());
        {
            let mut live = env.herdr.live.lock().unwrap();
            live.get_mut(run.pane_id.as_deref().unwrap()).unwrap().cold_resume_menu = Some(SYNTHETIC.to_string());
        }
        assert!(pending_at(&env, &run, t0 + Duration::from_secs(60)).await.is_err());
        keep_observing_pending(&env, &run, t0 + Duration::from_secs(60), 59).await;
        assert_eq!(alert_count(&env, &run).await, 0, "消失後重新出現要重新累積 60 秒");
        assert!(pending_at(&env, &run, t0 + Duration::from_secs(120)).await.is_err());
        assert_eq!(alert_count(&env, &run).await, 1);
    }
    #[tokio::test]
    async fn cold_resume_alert_timer_resets_after_a_second_pane_read_error() {
        let (env, _, run, _) = fixture(Some(SYNTHETIC)).await;
        let t0 = std::time::Instant::now();
        assert!(pending_at(&env, &run, t0).await.is_err());

        let pane = run.pane_id.as_deref().unwrap();
        env.herdr.live.lock().unwrap().get_mut(pane).unwrap().cold_resume_menu = Some(synthetic_on_resume());
        env.herdr.fail_after("pane.read", 1, tt::Fault::Refuse);
        assert!(pending_at(&env, &run, t0 + Duration::from_secs(20)).await.is_err());
        assert_eq!(alert_count(&env, &run).await, 0);
        assert!(env.herdr.calls_to("pane.send_keys").is_empty(), "第二次讀取失敗前不可按鍵");
        env.herdr.live.lock().unwrap().get_mut(pane).unwrap().cold_resume_menu = Some(SYNTHETIC.to_string());

        let restarted_at = t0 + Duration::from_secs(60);
        assert!(pending_at(&env, &run, restarted_at).await.is_err());
        keep_observing_pending(&env, &run, restarted_at, PENDING_ALERT_AFTER.as_secs() - 1).await;
        assert_eq!(alert_count(&env, &run).await, 0, "讀取錯誤後不可沿用中斷前的時間");
        assert!(pending_at(&env, &run, restarted_at + PENDING_ALERT_AFTER).await.is_err());
        assert_eq!(alert_count(&env, &run).await, 1);
    }
    #[tokio::test]
    async fn cold_resume_alert_restarts_after_an_observation_gap() {
        let (env, _, run, _) = fixture(Some(SYNTHETIC)).await;
        let t0 = std::time::Instant::now();
        assert!(pending_at(&env, &run, t0).await.is_err());

        let restarted_at = t0 + PENDING_OBSERVATION_GAP + Duration::from_secs(1);
        assert!(pending_at(&env, &run, restarted_at).await.is_err());
        keep_observing_pending(&env, &run, restarted_at, PENDING_ALERT_AFTER.as_secs() - 1).await;
        assert_eq!(alert_count(&env, &run).await, 0, "超過觀測間隔後從這次重新累積");
        assert!(pending_at(&env, &run, restarted_at + PENDING_ALERT_AFTER).await.is_err());
        assert_eq!(alert_count(&env, &run).await, 1);
    }
    #[tokio::test]
    async fn cold_resume_alert_for_patrol_routes_to_responder() {
        let (env, bot, run, _) = fixture(Some(SYNTHETIC)).await;
        crate::supervisor::store::get_or_init(&env.app.db).await.unwrap();
        crate::supervisor::store::set_env(&env.app.db, &bot.id, &env.project_id, "/tmp").await.unwrap();
        let t0 = std::time::Instant::now();
        assert!(pending_at(&env, &run, t0).await.is_err());
        keep_observing_pending(&env, &run, t0, PENDING_ALERT_AFTER.as_secs()).await;
        crate::supervisor::roles::classify(&env.app.db).await.unwrap();
        let (role, wake, payload): (String, i64, String) = sqlx::query_as(
            "SELECT role, wake, payload_json FROM supervisor_inbox WHERE event_key=?",
        )
        .bind(format!("ops_alert:daemon:claude_cold_resume_stuck:{}", run.id))
        .fetch_one(&env.app.db)
        .await
        .unwrap();
        assert_eq!((role.as_str(), wake), ("responder", 1));
        assert!(serde_json::from_str::<serde_json::Value>(&payload).unwrap()["to_role"] == "responder");
    }
    #[tokio::test]
    async fn cold_resume_alert_for_responder_defaults_to_patrol() {
        let (env, bot, run, _) = fixture(Some(SYNTHETIC)).await;
        crate::supervisor::roles::set_env(
            &env.app.db,
            crate::supervisor::roles::Role::Responder,
            &bot.id,
            &env.project_id,
            "/tmp",
        )
        .await
        .unwrap();
        let t0 = std::time::Instant::now();
        assert!(pending_at(&env, &run, t0).await.is_err());
        keep_observing_pending(&env, &run, t0, PENDING_ALERT_AFTER.as_secs()).await;
        crate::supervisor::roles::classify(&env.app.db).await.unwrap();
        let (role, wake, payload): (String, i64, String) = sqlx::query_as(
            "SELECT role, wake, payload_json FROM supervisor_inbox WHERE event_key=?",
        )
        .bind(format!("ops_alert:daemon:claude_cold_resume_stuck:{}", run.id))
        .fetch_one(&env.app.db)
        .await
        .unwrap();
        assert_eq!((role.as_str(), wake), ("patrol", 1));
        assert!(serde_json::from_str::<serde_json::Value>(&payload).unwrap().get("to_role").is_none());
    }
    #[tokio::test]
    async fn cold_resume_give_up_survives_a_poisoned_warn_table() {
        let _ = std::thread::spawn(|| {
            let _guard = gave_up().lock().unwrap();
            panic!("poison the shared warn table");
        })
        .join();
        assert!(gave_up().is_poisoned());
        let (env, _, run, _) = fixture(Some(SYNTHETIC)).await;
        let err = accept_if_shown(&env.app, &run).await.unwrap_err();
        assert_eq!(err.to_string(), PENDING);
        assert!(env.herdr.calls_to("pane.send_keys").is_empty());
    }
}
