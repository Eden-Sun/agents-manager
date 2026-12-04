mod tests {
    use crate::lifecycle_tests::prelude::*;
use crate::lifecycle::*;
use crate::lifecycle::poller::observed_status::*;
use crate::lifecycle::poller::observed_status::test_seams::*;
    use crate::capabilities::Db;
    use crate::testing as tt;

    const BUSY: &str = "❯ Work\n✻ Drizzling… (1m 24s · ↓ 6.2k tokens)\n──────\n❯\n──────\n";
    const IDLE: &str = "❯ Work\n⏺ Done\n✻ Cooked for 2s\n──────\n❯\n──────\n";
    const DRAFT: &str = "❯ Work\n⏺ Done\n✻ Cooked for 2s\n──────\n❯ ship it to prod now\n──────\n";

    struct Fixture {
        env: tt::Env,
        run: db::Run,
        turn: String,
        client: RunClient,
    }

    async fn fixture() -> Fixture {
        let env = tt::env().await;
        let bot = tt::claude_bot(&env.app, &env.project_id, "observed").await;
        let id = tt::fake_run(&env.app, &bot.id).await;
        let run = db::run(env.app.db(), &id).await.unwrap().unwrap();
        let conv = db::conversation_id(env.app.db(), &bot.id).await.unwrap();
        let turn = db::ulid();
        sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'web','in_flight','ok',?)")
            .bind(&turn).bind(conv).bind(&id).bind(db::now()).execute(env.app.db()).await.unwrap();
        let client = client_for_run(&env.app, &run).await.unwrap();
        env.herdr.agents.lock().unwrap().push(json!({
            "name": "agent", "agent": "claude", "pane_id": run.pane_id,
            "agent_status": "done", "revision": 1, "completion_seq": 30865,
        }));
        env.herdr.set_screen(run.pane_id.as_deref().unwrap(), BUSY);
        Fixture {
            env,
            run,
            turn,
            client,
        }
    }

    async fn status(f: &Fixture) -> String {
        db::run(f.env.app.db(), &f.run.id)
            .await
            .unwrap()
            .unwrap()
            .agent_status
    }

    async fn sample(f: &Fixture, text: &str) {
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        let stamp = Stamp::capture(&f.env.app, &run).await.unwrap();
        observe(&f.env.app, &f.client, &stamp, &f.turn, "claude", text)
            .await
            .unwrap();
    }

    async fn complete(f: &Fixture) {
        sqlx::query("UPDATE turns SET status='completed',completed_at=? WHERE id=?")
            .bind(db::now())
            .bind(&f.turn)
            .execute(f.env.app.db())
            .await
            .unwrap();
        f.env
            .herdr
            .set_screen(f.run.pane_id.as_deref().unwrap(), IDLE);
    }

    const PERMISSION: &str = "────────────────────────────────
 Bash command
 echo fixture
 Do you want to proceed?
 ❯ 1. Yes
   2. No
 Esc to cancel
";

    async fn permission_fixture() -> Fixture {
        let f = fixture().await;
        sqlx::query("UPDATE runs SET native_session_id='native-1',agent_status='working' WHERE id=?")
            .bind(&f.run.id).execute(f.env.app.db()).await.unwrap();
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), PERMISSION);
        f
    }

    fn notification(f: &Fixture) -> crate::hookrecv::HookBody {
        crate::hookrecv::HookBody {
            bot_id: f.run.bot_id.clone(), provider: "claude".into(),
            payload: json!({"hook_event_name":"Notification", "notification_type":"permission_prompt", "session_id":"native-1"}),
            received_at: Some(db::now()), truncated: false, run_id: Some(f.run.id.clone()),
        }
    }

    #[tokio::test]
    async fn permission_notification_wakes_fresh_screen_and_replay_is_idempotent() {
        let f = permission_fixture().await;
        assert!(crate::tui_prompts::permission_prompt(PERMISSION).is_some());
        let body = notification(&f);
        crate::hookrecv::process(&f.env.app, &body).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
        let since = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap().agent_status_since;
        crate::hookrecv::process(&f.env.app, &body).await.unwrap();
        assert_eq!(db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap().agent_status_since, since);
        assert_eq!(db::in_flight_turn(f.env.app.db(), &f.run.id).await.unwrap().unwrap().id, f.turn);
    }

    #[tokio::test]
    async fn remote_permission_notification_is_processed_once_from_inbox() {
        let f = permission_fixture().await;
        let body = notification(&f);
        assert!(crate::hook_inbox::accept(f.env.app.db(), &body, crate::hook_inbox::Source::Remote).await.unwrap().is_new());
        assert_eq!(crate::runners::hook_inbox::drain_once(&f.env.app).await.unwrap(), 1);
        assert_eq!(status(&f).await, "blocked");
        assert!(!crate::hook_inbox::accept(f.env.app.db(), &body, crate::hook_inbox::Source::Remote).await.unwrap().is_new());
        assert_eq!(crate::runners::hook_inbox::drain_once(&f.env.app).await.unwrap(), 0);
    }

    #[tokio::test]
    async fn permission_notification_retries_when_bot_lock_is_busy() {
        let f = permission_fixture().await;
        let body = notification(&f);
        let lock = f.env.app.bot_lock(&f.run.bot_id).await;
        let guard = lock.lock().await;
        assert!(crate::hookrecv::process(&f.env.app, &body).await.is_err());
        assert_eq!(status(&f).await, "working");
        drop(guard);
        crate::hookrecv::process(&f.env.app, &body).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
    }

    #[tokio::test]
    async fn permission_notification_rejects_old_or_unrelated_input() {
        let f = permission_fixture().await;
        let body = notification(&f);
        for variant in 0..10 {
            let mut event = body.clone();
            match variant {
                0 => event.run_id = Some("old-run".into()),
                1 => event.run_id = None,
                2 => event.payload["session_id"] = json!("old-session"),
                3 => event.payload["session_id"] = json!(null),
                4 => event.received_at = Some(db::iso_in(-300)),
                5 => event.received_at = None,
                6 => event.payload["notification_type"] = json!("idle_prompt"),
                7 => event.payload["agent_id"] = json!("child"),
                8 => event.payload["agent_id"] = json!(1),
                _ => event.truncated = true,
            }
            crate::hookrecv::process(&f.env.app, &event).await.unwrap();
            assert_eq!(status(&f).await, "working", "{variant}");
        }
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), IDLE);
        crate::hookrecv::process(&f.env.app, &body).await.unwrap();
        assert_eq!(status(&f).await, "working");
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "Choose an option\n❯ 1. First\n  2. Second\n");
        crate::hookrecv::process(&f.env.app, &body).await.unwrap();
        assert_eq!(status(&f).await, "working");
    }

    #[tokio::test]
    async fn late_permission_notification_cannot_reopen_a_terminal_turn() {
        let f = permission_fixture().await;
        let body = notification(&f);
        sqlx::query("UPDATE turns SET status='completed',completed_at=? WHERE id=?")
            .bind(db::now()).bind(&f.turn).execute(f.env.app.db()).await.unwrap();
        crate::hookrecv::process(&f.env.app, &body).await.unwrap();
        assert_eq!(status(&f).await, "working");
        assert!(!menu_owned(&f.run.id));
    }

    #[tokio::test]
    async fn permission_notification_cannot_reopen_a_turn_completed_during_read() {
        let f = permission_fixture().await;
        let app = f.env.app.clone();
        let turn = f.turn.clone();
        crate::race_point::arm("observed_menu_before_cas", &f.run.id, move || async move {
            sqlx::query("UPDATE turns SET status='completed',completed_at=? WHERE id=?")
                .bind(db::now()).bind(&turn).execute(app.db()).await.unwrap();
        });
        crate::hookrecv::process(&f.env.app, &notification(&f)).await.unwrap();
        assert_eq!(status(&f).await, "working");
        assert!(!menu_owned(&f.run.id));
    }

    #[tokio::test]
    async fn permission_notification_cannot_cross_session_or_run_change_during_read() {
        for field in ["native_session_id", "state"] {
            let f = permission_fixture().await;
            let app = f.env.app.clone();
            let id = f.run.id.clone();
            crate::race_point::arm("observed_menu_before_cas", &f.run.id, move || async move {
                let query = if field == "state" { "UPDATE runs SET state='stopped' WHERE id=?" } else { "UPDATE runs SET native_session_id='new-session' WHERE id=?" };
                sqlx::query(query).bind(&id).execute(app.db()).await.unwrap();
            });
            crate::hookrecv::process(&f.env.app, &notification(&f)).await.unwrap();
            assert_eq!(status(&f).await, "working", "{field}");
            assert!(!menu_owned(&f.run.id));
        }
    }

    #[tokio::test]
    async fn prompt_submit_does_not_confirm_delivery() {
        let f = permission_fixture().await;
        sqlx::query("UPDATE turns SET delivery_verified=0 WHERE id=?").bind(&f.turn).execute(f.env.app.db()).await.unwrap();
        let mut body = notification(&f);
        body.payload = json!({"hook_event_name":"UserPromptSubmit", "session_id":"native-1", "prompt":"fixture"});
        crate::hookrecv::process(&f.env.app, &body).await.unwrap();
        let verified: i64 = sqlx::query_scalar("SELECT delivery_verified FROM turns WHERE id=?").bind(&f.turn).fetch_one(f.env.app.db()).await.unwrap();
        assert_eq!(verified, 0);
        assert_eq!(status(&f).await, "working");
    }

    #[tokio::test]
    async fn p63_synthetic_in_flight_menu_is_blocked() {
        let f = fixture().await;
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "Choose an option\n❯ 1. First\n  2. Second\n");
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked", "in-flight menu should be visible");
    }

    #[tokio::test]
    async fn in_flight_menu_blocks_only_delivered_turn_and_clears_after_two_reads() {
        let f = fixture().await;
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "Choose an option\n❯ 1. First\n  2. Second\n");
        sqlx::query("UPDATE turns SET delivery='pending' WHERE id=?").bind(&f.turn).execute(f.env.app.db()).await.unwrap();
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "idle");
        sqlx::query("UPDATE turns SET delivery='ok' WHERE id=?").bind(&f.turn).execute(f.env.app.db()).await.unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
        let now = std::time::Instant::now();
        crate::lifecycle::stuck_turns::observe_at(&f.run.id, "idle", now - std::time::Duration::from_secs(600));
        let closed = crate::lifecycle::stuck_turns::sweep_at(&f.env.app, None, now, std::time::Duration::from_secs(300)).await;
        assert!(!closed.contains(&f.turn));
        assert!(db::in_flight_turn(f.env.app.db(), &f.run.id).await.unwrap().is_some());
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), IDLE);
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "__READ_ERROR__");
        observe_menu(&f.env.app, &run).await.unwrap();
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), IDLE);
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "unknown");
        assert_eq!(crate::lifecycle::queue::take_scheduled_flush_count(&f.run.bot_id), 0);
    }

    #[tokio::test]
    async fn in_flight_menu_receipt_cannot_restore_a_new_turn() {
        let f = fixture().await;
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "Choose an option\n❯ 1. First\n  2. Second\n");
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
        complete(&f).await;
        let conversation = db::conversation_id(f.env.app.db(), &f.run.bot_id).await.unwrap();
        sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'web','in_flight','ok',?)")
            .bind(db::ulid()).bind(conversation).bind(&f.run.id).bind(db::iso_in(1))
            .execute(f.env.app.db()).await.unwrap();
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
        assert!(!menu_owned(&f.run.id));
    }

    #[tokio::test]
    async fn delayed_in_flight_menu_read_cannot_block_a_new_turn() {
        let f = fixture().await;
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "Choose an option\n❯ 1. First\n  2. Second\n");
        let app = f.env.app.clone(); let turn = f.turn.clone(); let run_id = f.run.id.clone();
        let bot_id = f.run.bot_id.clone();
        crate::race_point::arm("observed_menu_before_cas", &f.run.id, move || async move {
            sqlx::query("UPDATE turns SET status='completed',completed_at=? WHERE id=?")
                .bind(db::now()).bind(&turn).execute(app.db()).await.unwrap();
            let conversation = db::conversation_id(app.db(), &bot_id).await.unwrap();
            sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'web','in_flight','ok',?)")
                .bind(db::ulid()).bind(conversation).bind(&run_id).bind(db::iso_in(1))
                .execute(app.db()).await.unwrap();
        });
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "idle");
        assert!(!menu_owned(&f.run.id));
    }

    #[tokio::test]
    async fn in_flight_menu_allows_normal_turn_completion() {
        let f = fixture().await;
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "Choose an option\n❯ 1. First\n  2. Second\n");
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
        f.env.herdr.live_pane(f.run.pane_id.as_deref().unwrap(), crate::testing::LivePane { width: Some(120), ..Default::default() });
        let queued = crate::lifecycle::prompt_from_api_queue_if_busy(
            &f.env.app, &f.run.bot_id, "Synthetic next message", "p63-queue", &[],
            crate::lifecycle::RelaySrc::trusted(None), false, None,
        ).await.unwrap();
        assert_eq!(queued.delivery, "queued");
        let hook = crate::hookrecv::HookBody {
            bot_id: f.run.bot_id.clone(), provider: "claude".into(),
            payload: json!({"hook_event_name": "Stop", "last_assistant_message": "Synthetic completed answer"}),
            received_at: None, truncated: false, run_id: Some(f.run.id.clone()),
        };
        crate::hookrecv::process(&f.env.app, &hook).await.unwrap();
        assert!(db::in_flight_turn(f.env.app.db(), &f.run.id).await.unwrap().is_none());
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), IDLE);
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "unknown", "the queued turn must not invalidate the menu owner");
        crate::lifecycle::queue::take_scheduled_flush_count(&f.run.bot_id);
        let ev = crate::herdr::Event {
            event: "pane_agent_status_changed".into(),
            data: json!({"agent": "claude", "pane_id": f.run.pane_id, "agent_status": "idle"}),
        };
        crate::runners::events::handle_status(&f.env.app, "local", "test", &ev).await;
        assert_eq!(status(&f).await, "idle");
        assert!(crate::lifecycle::queue::take_scheduled_flush_count(&f.run.bot_id) > 0,
            "the observed idle transition must request a queue flush");
        crate::lifecycle::queue::flush_queued_locked(&f.env.app, &f.run.bot_id).await.unwrap();
        let delivered = tt::eventually!(db::in_flight_turn(f.env.app.db(), &f.run.id).await.unwrap()
            .is_some_and(|turn| turn.id == queued.turn_id && turn.delivery == "ok"));
        let row: (String, String, Option<String>, Option<String>, i64) = sqlx::query_as(
            "SELECT status,delivery,run_id,start_error,flush_retries FROM turns WHERE id=?")
            .bind(&queued.turn_id).fetch_one(f.env.app.db()).await.unwrap();
        eprintln!("queue metadata: {:?}, prompt calls: {}, pane send calls: {}", row,
            f.env.herdr.calls_to("agent.prompt").len(), f.env.herdr.calls_to("pane.send_text").len());
        assert!(delivered, "the exact queued turn must be delivered after the observed idle event");
    }

    #[tokio::test]
    async fn a_completed_fallback_with_a_live_menu_is_blocked_without_an_in_flight_turn() {
        let f = fixture().await;
        sqlx::query("UPDATE turns SET status='completed_fallback',completed_at=? WHERE id=?")
            .bind(db::now()).bind(&f.turn).execute(f.env.app.db()).await.unwrap();
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "Choose an option\n❯ 1. First\n  2. Second\n");
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked", "a live menu must be visible after the turn is closed");
    }

    #[tokio::test]
    async fn menu_requires_two_fresh_clear_reads_and_releases_to_unknown() {
        let f = fixture().await;
        sqlx::query("UPDATE turns SET status='completed_fallback',completed_at=? WHERE id=?")
            .bind(db::now()).bind(&f.turn).execute(f.env.app.db()).await.unwrap();
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "Choose an option\n❯ 1. First\n  2. Second\n");
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), IDLE);
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "__READ_ERROR__");
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), IDLE);
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked", "failed reads reset the consecutive count");
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "unknown");
        assert_eq!(crate::lifecycle::queue::take_scheduled_flush_count(&f.run.bot_id), 0);
    }

    #[tokio::test]
    async fn late_working_finish_does_not_remove_menu_receipt() {
        let f = fixture().await;
        sample(&f, BUSY).await;
        sqlx::query("UPDATE turns SET status='completed_fallback',completed_at=? WHERE id=?")
            .bind(db::now()).bind(&f.turn).execute(f.env.app.db()).await.unwrap();
        sqlx::query("UPDATE runs SET agent_status='idle' WHERE id=?")
            .bind(&f.run.id).execute(f.env.app.db()).await.unwrap();
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "Choose an option\n❯ 1. First\n  2. Second\n");
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
        finish(&f.env.app, &f.run.id, &f.turn).await.unwrap();
        assert!(menu_owned(&f.run.id));
        assert_eq!(status(&f).await, "blocked");
    }

    #[tokio::test]
    async fn menu_followed_by_working_also_releases_only_after_two_reads() {
        let f = fixture().await;
        sqlx::query("UPDATE turns SET status='completed_fallback',completed_at=? WHERE id=?")
            .bind(db::now()).bind(&f.turn).execute(f.env.app.db()).await.unwrap();
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "Choose an option\n❯ 1. First\n  2. Second\n");
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), BUSY);
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "unknown");
        assert_eq!(crate::lifecycle::queue::take_scheduled_flush_count(&f.run.bot_id), 0);
    }

    #[tokio::test]
    async fn a_new_turn_fences_the_old_menu_receipt() {
        let f = fixture().await;
        sqlx::query("UPDATE turns SET status='completed_fallback',completed_at=? WHERE id=?")
            .bind(db::now()).bind(&f.turn).execute(f.env.app.db()).await.unwrap();
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "Choose an option\n❯ 1. First\n  2. Second\n");
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        let conversation = db::conversation_id(f.env.app.db(), &f.run.bot_id).await.unwrap();
        sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'web','in_flight','ok',?)")
            .bind(db::ulid()).bind(conversation).bind(&f.run.id).bind(db::iso_in(1))
            .execute(f.env.app.db()).await.unwrap();
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), IDLE);
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        observe_menu(&f.env.app, &run).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
        assert!(!menu_owned(&f.run.id));
    }

    #[tokio::test]
    async fn cached_idle_with_live_busy_is_working_then_completed_is_idle() {
        let f = fixture().await;
        sample(&f, BUSY).await;
        assert_eq!(
            status(&f).await,
            "working",
            "Herdr's stale done must not hide a real busy pane"
        );
        complete(&f).await;
        finish(&f.env.app, &f.run.id, &f.turn).await.unwrap();
        assert_eq!(status(&f).await, "idle");
        assert_eq!(
            crate::lifecycle::queue::take_scheduled_flush_count(&f.run.bot_id),
            1,
            "restoring idle must wake the queue even without a Herdr idle edge"
        );
    }

    #[tokio::test]
    async fn an_unsent_draft_in_the_composer_does_not_block_the_restore() {
        let f = fixture().await;
        sample(&f, BUSY).await;
        assert_eq!(status(&f).await, "working");
        complete(&f).await;
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), DRAFT);
        finish(&f.env.app, &f.run.id, &f.turn).await.unwrap();
        assert_eq!(status(&f).await, "idle", "composer draft must not keep the run working");
    }

    fn no_background_jobs(app: &std::sync::Arc<crate::state::App>, run_id: &str) {
        crate::background_jobs::record(&mut app.background_jobs.lock().unwrap(), run_id, 0);
    }

    async fn stale_working(f: &Fixture, minutes_ago: i64, screen: &str) -> db::Run {
        sqlx::query("UPDATE runs SET agent_status='working' WHERE id=?").bind(&f.run.id).execute(f.env.app.db()).await.unwrap();
        let old = db::iso_in(-minutes_ago * 60);
        sqlx::query("UPDATE runs SET agent_status_since=? WHERE id=?").bind(&old).bind(&f.run.id).execute(f.env.app.db()).await.unwrap();
        sqlx::query("UPDATE turns SET status='completed',completed_at=? WHERE id=?").bind(&old).bind(&f.turn).execute(f.env.app.db()).await.unwrap();
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), screen);
        no_background_jobs(&f.env.app, &f.run.id);
        db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap()
    }

    #[tokio::test]
    async fn a_run_stuck_at_working_after_its_turn_ended_is_settled_by_the_sweep() {
        let f = fixture().await;
        let run = stale_working(&f, 10, DRAFT).await;
        assert!(settle_stale_working(&f.env.app, &run).await.unwrap());
        assert_eq!(status(&f).await, "idle");
    }

    async fn explicit_stale(f: &Fixture, secs_ago: i64, screen: &str, turn_status: &str, native: bool, interrupted: bool) -> db::Run {
        let db = f.env.app.db();
        sqlx::query("UPDATE runs SET agent_status='working' WHERE id=?").bind(&f.run.id).execute(db).await.unwrap();
        let old = db::iso_in(-secs_ago);
        sqlx::query("UPDATE runs SET agent_status_since=? WHERE id=?").bind(&old).bind(&f.run.id).execute(db).await.unwrap();
        sqlx::query("UPDATE turns SET status=?,completed_at=?,native_turn_id=? WHERE id=?")
            .bind(turn_status).bind(&old).bind(native.then_some("native-turn")).bind(&f.turn).execute(db).await.unwrap();
        if interrupted {
            sqlx::query("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at)
                SELECT ?,conversation_id,id,'system',?,'system',? FROM turns WHERE id=?")
                .bind(db::ulid()).bind(crate::lifecycle::interruption::INTERRUPT_NOTE).bind(&old).bind(&f.turn)
                .execute(db).await.unwrap();
        }
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), screen);
        no_background_jobs(&f.env.app, &f.run.id);
        db::run(db, &f.run.id).await.unwrap().unwrap()
    }

    const INTERRUPTED_SCREEN: &str = "  ⏵⏵ bypass permissions on · esc to interrupt\n  ⎿  Interrupted · What should Claude do instead?\n──────\n❯\n──────\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n";

    #[tokio::test]
    async fn an_interrupted_turn_settles_after_two_idle_reads_within_the_short_window() {
        let f = fixture().await;
        let run = explicit_stale(&f, 20, INTERRUPTED_SCREEN, "failed", false, true).await;
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap(), "first idle read only records");
        assert_eq!(status(&f).await, "working");
        tokio::time::sleep(std::time::Duration::from_millis(2100)).await;
        assert!(settle_stale_working(&f.env.app, &run).await.unwrap(), "second idle read settles");
        assert_eq!(status(&f).await, "idle");
    }

    #[tokio::test]
    async fn a_stop_received_turn_settles_on_the_short_window_too() {
        let f = fixture().await;
        let run = explicit_stale(&f, 20, IDLE, "completed", true, false).await;
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap());
        tokio::time::sleep(std::time::Duration::from_millis(2100)).await;
        assert!(settle_stale_working(&f.env.app, &run).await.unwrap());
        assert_eq!(status(&f).await, "idle");
    }

    #[tokio::test]
    async fn the_short_window_needs_explicit_end_evidence() {
        let f = fixture().await;
        let run = explicit_stale(&f, 20, IDLE, "failed", false, false).await;
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap(), "abandoned or aborted turns keep the 120s window");
        tokio::time::sleep(std::time::Duration::from_millis(2100)).await;
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap());
        assert_eq!(status(&f).await, "working");
    }

    #[tokio::test]
    async fn a_busy_footer_of_our_own_blocks_the_short_window() {
        let f = fixture().await;
        let busy_footer = "❯ Work\n⏺ Done\n──────\n❯\n──────\n  ⏵⏵ bypass permissions on · esc to interrupt\n";
        let run = explicit_stale(&f, 20, busy_footer, "failed", false, true).await;
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap());
        tokio::time::sleep(std::time::Duration::from_millis(2100)).await;
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap());
        assert_eq!(status(&f).await, "working");
    }

    #[tokio::test]
    async fn background_jobs_block_the_short_window() {
        let f = fixture().await;
        let run = explicit_stale(&f, 20, INTERRUPTED_SCREEN, "failed", false, true).await;
        crate::background_jobs::record(&mut f.env.app.background_jobs.lock().unwrap(), &run.id, 1);
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap());
        tokio::time::sleep(std::time::Duration::from_millis(2100)).await;
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap());
        assert_eq!(status(&f).await, "working");
    }

    const FRAME: &str = "────────────────────────────────────────────────────";
    const MODE_BUSY: &str = "  ⏵⏵ auto mode on (shift+tab to cycle) · esc to interrupt";
    const MODE_IDLE: &str = "  ⏵⏵ auto mode on (shift+tab to cycle) · ← for agents";

    #[tokio::test]
    async fn active_claude_chrome_prevents_the_stale_working_correction() {
        let f = fixture().await;
        for (body, footer) in [
            ("● Bash(openssl speed -seconds 15 sha256)\n  ⎿  Running…", MODE_BUSY),
            ("● Bash(benchmark fixture)\n  ⎿  Running…", MODE_IDLE),
            ("✻ Compacting conversation…", MODE_IDLE),
            ("✶ Infusing… (1s)", MODE_BUSY),
            ("● Waiting for the API", MODE_BUSY),
            ("● Done", "  ⏵⏵ auto mode on (shift+tab to cycle) · 1 shell"),
        ] {
            let screen = format!("{body}\n\n{FRAME}\n❯\n{FRAME}\n{footer}\n");
            let run = stale_working(&f, 10, &screen).await;
            assert!(!settle_stale_working(&f.env.app, &run).await.unwrap(), "{screen}");
            assert_eq!(status(&f).await, "working");
            assert_eq!(crate::lifecycle::queue::take_scheduled_flush_count(&run.bot_id), 0);
        }
    }

    #[tokio::test]
    async fn a_valid_precompact_hook_holds_working_even_with_an_empty_composer() {
        let f = fixture().await;
        let run = stale_working(&f, 10, IDLE).await;
        am_base::compacting::begin(&run.id, chrono::Utc::now() - chrono::Duration::minutes(3));
        let result = settle_stale_working(&f.env.app, &run).await.unwrap();
        am_base::compacting::end(&run.id);
        assert!(!result);
        assert_eq!(status(&f).await, "working");
    }

    async fn report_working(app: &std::sync::Arc<crate::state::App>, run: &db::Run) {
        let event = crate::herdr::Event {
            event: "pane.agent_status_changed".into(),
            data: json!({"pane_id": run.pane_id, "agent": "claude", "agent_status": "working"}),
        };
        crate::runners::events::handle_status(app, crate::config::LOCAL_HOST, "test", &event).await;
    }

    #[tokio::test]
    async fn unreadable_claude_working_repeats_do_not_mutate_the_run() {
        let f = fixture().await;
        f.env.herdr.agents.lock().unwrap()[0]["agent_status"] = json!("working");
        let run = stale_working(&f, 10, IDLE).await;
        assert!(settle_stale_working(&f.env.app, &run).await.unwrap());
        f.env.herdr.fail_next("pane.read", tt::Fault::Refuse);
        report_working(&f.env.app, &run).await;
        assert_eq!(status(&f).await, "idle");
        assert!(db::in_flight_turn(&f.env.app.db, &run.id).await.unwrap().is_none());
    }

    #[tokio::test]
    async fn the_first_working_report_after_restart_still_requires_live_evidence() {
        for reconcile_first in [false, true] {
            let f = fixture().await;
            let run = stale_working(&f, 10, IDLE).await;
            assert!(settle_stale_working(&f.env.app, &run).await.unwrap());
            f.env.herdr.agents.lock().unwrap()[0] = json!({
                "name": "agent", "agent": "claude", "agent_status": "working", "pane_id": run.pane_id,
                "workspace_id": "ws-1", "tab_id": "tab-1",
            });
            let app = tt::restart_app(&f.env).await;
            if reconcile_first {
                crate::reconcile::reconcile_host_locked(&app, crate::config::LOCAL_HOST).await.unwrap();
                report_working(&app, &run).await;
            } else {
                report_working(&app, &run).await;
                crate::reconcile::reconcile_host_locked(&app, crate::config::LOCAL_HOST).await.unwrap();
            }
            assert_eq!(status(&f).await, "idle");
            assert!(db::in_flight_turn(&app.db, &run.id).await.unwrap().is_none());
        }
    }

    #[tokio::test]
    async fn terminal_submit_is_recorded_even_if_working_arrives_before_redraw() {
        let f = fixture().await;
        let app = &f.env.app;
        let pane = f.run.pane_id.as_deref().unwrap();
        f.env.herdr.agents.lock().unwrap()[0]["agent_status"] = json!("working");
        sqlx::query("UPDATE runs SET native_session_id='fixture-native' WHERE id=?")
            .bind(&f.run.id).execute(&app.db).await.unwrap();
        let run = stale_working(&f, 10, IDLE).await;
        assert!(settle_stale_working(app, &run).await.unwrap());

        for (idx, screen) in [DRAFT, IDLE].into_iter().enumerate() {
            f.env.herdr.set_screen(pane, screen);
            report_working(app, &run).await;
            let hook = crate::hookrecv::HookBody {
                provider: "claude".into(),
                bot_id: run.bot_id.clone(),
                run_id: Some(run.id.clone()),
                received_at: Some(db::now()),
                truncated: false,
                payload: json!({
                    "hook_event_name": "UserPromptSubmit", "session_id": "fixture-native",
                    "prompt_id": format!("prompt-{idx}"), "prompt": format!("Terminal request {idx}"),
                }),
            };
            let event_id = db::ulid();
            crate::hookrecv::process_for(app, &hook, Some(&event_id)).await.unwrap();
            report_working(app, &run).await;
            crate::hookrecv::process_for(app, &hook, Some(&event_id)).await.unwrap();
            let external = db::in_flight_turn(&app.db, &run.id).await.unwrap().unwrap();
            assert_eq!(external.origin, "external");
            let count: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM turns WHERE run_id=? AND origin='external'")
                .bind(&run.id).fetch_one(&app.db).await.unwrap();
            assert_eq!(count, idx as i64 + 1);
            let mut stop = hook.clone();
            stop.payload = json!({
                "hook_event_name": "Stop", "session_id": "fixture-native",
                "prompt_id": format!("prompt-{idx}"), "last_assistant_message": "Done.",
            });
            let stop_event = db::ulid();
            crate::hookrecv::process_for(app, &stop, Some(&stop_event)).await.unwrap();
            assert_eq!(crate::lifecycle::run_state::turn_status(app, &external.id).await, "completed");
            sqlx::query("UPDATE runs SET agent_status='idle' WHERE id=?")
                .bind(&run.id).execute(&app.db).await.unwrap();
            crate::hookrecv::process_for(app, &hook, Some(&event_id)).await.unwrap();
            assert!(db::in_flight_turn(&app.db, &run.id).await.unwrap().is_none());
        }
    }

    fn submit(run: &db::Run, prompt: &str, secs_ago: i64) -> crate::hookrecv::HookBody {
        crate::hookrecv::HookBody {
            provider: "claude".into(),
            bot_id: run.bot_id.clone(),
            run_id: Some(run.id.clone()),
            received_at: Some(db::iso_in(-secs_ago)),
            truncated: false,
            payload: json!({
                "hook_event_name": "UserPromptSubmit", "session_id": "fixture-native",
                "prompt_id": format!("id-{prompt}"), "prompt": prompt,
            }),
        }
    }

    async fn deliver(app: &std::sync::Arc<crate::state::App>, hook: &crate::hookrecv::HookBody) {
        assert!(crate::hook_inbox::accept(&app.db, hook, crate::hook_inbox::Source::Http).await.unwrap().is_new());
        assert_eq!(crate::runners::hook_inbox::drain_once(app).await.unwrap(), 1);
    }

    async fn user_texts(app: &std::sync::Arc<crate::state::App>, turn: &str) -> Vec<String> {
        sqlx::query_scalar("SELECT content FROM messages WHERE turn_id=? AND role='user' ORDER BY created_at")
            .bind(turn).fetch_all(&app.db).await.unwrap()
    }

    async fn external_without_a_prompt(f: &Fixture) -> (db::Run, String) {
        let app = &f.env.app;
        sqlx::query("UPDATE runs SET native_session_id='fixture-native' WHERE id=?")
            .bind(&f.run.id).execute(&app.db).await.unwrap();
        let run = stale_working(f, 10, BUSY).await;
        let conv = db::conversation_id(&app.db, &run.bot_id).await.unwrap();
        let turn = db::ulid();
        sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'external','in_flight','ok',?)")
            .bind(&turn).bind(conv).bind(&run.id).bind(db::now()).execute(&app.db).await.unwrap();
        (run, turn)
    }

    #[tokio::test]
    async fn a_terminal_submit_from_an_unrecorded_turn_is_not_written_into_the_next_one() {
        let f = fixture().await;
        let (run, turn) = external_without_a_prompt(&f).await;
        let app = &f.env.app;
        deliver(app, &submit(&run, "The earlier request", 45)).await;
        assert!(user_texts(app, &turn).await.is_empty());
        deliver(app, &submit(&run, "The current request", 0)).await;
        assert_eq!(user_texts(app, &turn).await, ["The current request"]);
        assert_eq!(db::in_flight_turn(&app.db, &run.id).await.unwrap().unwrap().id, turn);
    }

    #[tokio::test]
    async fn a_terminal_submit_overtaken_by_a_later_hook_is_not_written_into_the_next_turn() {
        for overtaken_by in ["UserPromptSubmit", "Stop"] {
            let f = fixture().await;
            let (run, turn) = external_without_a_prompt(&f).await;
            let app = &f.env.app;
            let mut later = submit(&run, "/status", 2);
            later.payload["hook_event_name"] = json!(overtaken_by);
            assert!(crate::hook_inbox::accept(&app.db, &later, crate::hook_inbox::Source::Http).await.unwrap().is_new());
            sqlx::query("UPDATE hook_events SET processed_at=?").bind(db::now()).execute(&app.db).await.unwrap();
            deliver(app, &submit(&run, "The earlier request", 4)).await;
            assert!(user_texts(app, &turn).await.is_empty(), "{overtaken_by}");
            deliver(app, &submit(&run, "The current request", 0)).await;
            assert_eq!(user_texts(app, &turn).await, ["The current request"]);
        }
    }

    #[tokio::test]
    async fn a_terminal_submit_just_before_the_working_edge_still_names_its_turn() {
        let f = fixture().await;
        let (run, turn) = external_without_a_prompt(&f).await;
        deliver(&f.env.app, &submit(&run, "The current request", 3)).await;
        assert_eq!(user_texts(&f.env.app, &turn).await, ["The current request"]);
    }

    #[tokio::test]
    async fn macos_local_a_standalone_interrupt_footer_is_working() {
        let screen = format!("{FRAME}\n❯\n{FRAME}\n  esc to interrupt\n");
        assert_eq!(claude_idle_evidence("interrupt-footer", Some(&screen), Some(0)), ClaudeIdleEvidence::Working);
    }

    #[tokio::test]
    async fn claude_2_1_336_real_frames_are_judged_by_the_job_count_they_carry() {
        let frame = |name: &str| -> &'static str {
            match name {
                "idle-default" => include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.336-idle-default.txt"),
                "idle-bypass" => include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.336-idle-bypass.txt"),
                "idle-quoted-body" => include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.336-idle-quoted-body.txt"),
                "idle-quoted-indent4" => include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.336-idle-quoted-indent4.txt"),
                "working-default" => include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.336-working-default.txt"),
                "working-bypass" => include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.336-working-bypass.txt"),
                "background-shell" => include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.336-background-shell.txt"),
                other => panic!("unknown frame {other}"),
            }
        };
        for name in ["idle-default", "idle-bypass", "idle-quoted-body", "idle-quoted-indent4"] {
            assert_eq!(claude_idle_evidence("real-frame", Some(frame(name)), Some(0)), ClaudeIdleEvidence::Idle, "{name}");
            assert_eq!(claude_idle_evidence("real-frame", Some(frame(name)), None), ClaudeIdleEvidence::Unknown, "{name} without a job count");
        }
        for name in ["working-default", "working-bypass", "background-shell"] {
            assert_eq!(claude_idle_evidence("real-frame", Some(frame(name)), None), ClaudeIdleEvidence::Working, "{name}");
        }
    }

    #[tokio::test]
    async fn macos_local_restarted_receipts_hold_for_recent_main_precompact_only() {
        use crate::lifecycle::poller::{claude_working_report, ClaudeWorkingReport::{Idle, Unknown}};
        for end in [Some(("PostCompact", None)), Some(("SessionStart", Some("compact"))), None] {
            let f = fixture().await;
            let app = &f.env.app;
            sqlx::query("UPDATE runs SET native_session_id='fixture-native' WHERE id=?")
                .bind(&f.run.id).execute(&app.db).await.unwrap();
            let run = stale_working(&f, 10, IDLE).await;
            assert!(settle_stale_working(app, &run).await.unwrap());
            let mut hook = submit(&run, "", 2);
            hook.payload = json!({"hook_event_name": "PreCompact", "session_id": "fixture-native"});
            deliver(app, &hook).await;

            let app = tt::restart_app(&f.env).await;
            am_base::compacting::end(&run.id);
            no_background_jobs(&app, &run.id);
            let fresh = db::run(&app.db, &run.id).await.unwrap().unwrap();
            let conv = db::conversation_id(&app.db, &run.bot_id).await.unwrap();
            let queued = db::ulid();
            sqlx::query("INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at,awaits_idle,prompt_text)
                         VALUES(?,?,'web','queued','pending',?,1,'Queued after restart')")
                .bind(&queued).bind(&conv).bind(db::now()).execute(&app.db).await.unwrap();
            crate::lifecycle::queue::flush_queued_locked(&app, &run.bot_id).await.unwrap();
            assert_eq!(crate::lifecycle::run_state::turn_status(&app, &queued).await, "queued");
            assert!(!f.env.herdr.methods().iter().any(|m| m == "pane.send_text" || m == "agent.prompt"));
            assert_eq!(claude_working_report(&app, &fresh).await, Unknown);

            if let Some((event, source)) = end {
                hook.received_at = Some(db::now());
                hook.payload = json!({"hook_event_name": event, "session_id": "fixture-native", "source": source});
                deliver(&app, &hook).await;
            } else {
                sqlx::query("UPDATE hook_events SET received_at=? WHERE bot_id=?")
                    .bind(db::iso_in(-901)).bind(&run.bot_id).execute(&app.db).await.unwrap();
            }
            let fresh = db::run(&app.db, &run.id).await.unwrap().unwrap();
            assert_eq!(claude_working_report(&app, &fresh).await, Idle);
        }
    }

    #[tokio::test]
    async fn reconcile_before_the_spool_replay_does_not_call_a_run_with_background_work_idle() {
        use crate::lifecycle::poller::{claude_working_report, ClaudeWorkingReport};
        let f = fixture().await;
        sqlx::query("UPDATE runs SET native_session_id='fixture-native' WHERE id=?")
            .bind(&f.run.id).execute(&f.env.app.db).await.unwrap();
        let run = stale_working(&f, 10, IDLE).await;
        assert!(settle_stale_working(&f.env.app, &run).await.unwrap());
        f.env.herdr.agents.lock().unwrap()[0] = json!({
            "name": "agent", "agent": "claude", "agent_status": "working", "pane_id": run.pane_id,
            "workspace_id": "ws-1", "tab_id": "tab-1",
        });

        let app = tt::restart_app(&f.env).await;
        let mut stop = submit(&run, "", 0);
        stop.payload = json!({
            "hook_event_name": "Stop", "session_id": "fixture-native", "prompt_id": "while-down",
            "last_assistant_message": "Started the build.",
            "background_tasks": [{"id": "shell-1", "type": "shell", "status": "running", "description": "build", "command": "make"}],
        });
        let dir = crate::hookrecv::HookHost::hook_bot_dir(&app, &run.bot_id).unwrap();
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(dir.join("hook-spool.jsonl"), format!("{}\n", serde_json::to_string(&stop).unwrap())).unwrap();

        crate::reconcile::reconcile_host_locked(&app, crate::config::LOCAL_HOST).await.unwrap();
        let now = db::run(&app.db, &run.id).await.unwrap().unwrap();
        assert_eq!(claude_working_report(&app, &now).await, ClaudeWorkingReport::Unknown);

        crate::runners::hookrecv::replay_host(&app, crate::config::LOCAL_HOST).await;
        crate::runners::hook_inbox::drain_once(&app).await.unwrap();
        assert_eq!(crate::background_jobs::known(&app, &run.id), Some(1));
        crate::reconcile::reconcile_host_locked(&app, crate::config::LOCAL_HOST).await.unwrap();
        assert_eq!(status(&f).await, "working");
        assert!(!settle_stale_working(&app, &db::run(&app.db, &run.id).await.unwrap().unwrap()).await.unwrap());
    }

    #[tokio::test]
    async fn a_working_run_is_not_settled_until_its_background_work_has_been_read() {
        let f = fixture().await;
        let run = stale_working(&f, 10, IDLE).await;
        let app = tt::restart_app(&f.env).await;
        assert!(!settle_stale_working(&app, &run).await.unwrap());
        assert_eq!(status(&f).await, "working");
        no_background_jobs(&app, &run.id);
        assert!(settle_stale_working(&app, &run).await.unwrap());
        assert_eq!(status(&f).await, "idle");
    }

    #[tokio::test]
    async fn an_adopted_working_run_with_no_status_timestamp_can_settle() {
        let f = fixture().await;
        let run = stale_working(&f, 10, IDLE).await;
        sqlx::query("UPDATE runs SET adopted=1, agent_status_since=NULL, started_at=? WHERE id=?")
            .bind(db::iso_in(-900)).bind(&run.id).execute(&f.env.app.db).await.unwrap();
        let run = db::run(&f.env.app.db, &run.id).await.unwrap().unwrap();
        assert!(settle_stale_working(&f.env.app, &run).await.unwrap());
        assert_eq!(status(&f).await, "idle");
    }

    const QUOTED_PANE_OUTPUT: &str = "\
● Bash(herdr pane read w2:pChild | tail -25)
  ⎿  * Drizzling… (2m 10s · ↓ 1.4k tokens)
     ────────────────────────────────────────────────────
     ❯
     ────────────────────────────────────────────────────
       ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt

● 已完成資料核對。

✻ Worked for 5s

";

    fn quoted_pane() -> tt::LivePane {
        tt::LivePane {
            transcript: QUOTED_PANE_OUTPUT.lines().map(str::to_owned).collect(),
            width: Some(120),
            no_spinner: true,
            ..Default::default()
        }
    }

    #[tokio::test]
    async fn quoted_pane_spinner_does_not_reblock_delivery_or_invent_an_external_turn() {
        let f = fixture().await;
        let app = &f.env.app;
        let pane = f.run.pane_id.as_deref().unwrap();
        f.env.herdr.agents.lock().unwrap()[0] = json!({
            "name": "agent", "agent": "claude", "agent_status": "working", "pane_id": pane,
            "workspace_id": "ws-1", "tab_id": "tab-1",
        });
        let terminal = quoted_pane();
        let run = stale_working(&f, 10, &terminal.render()).await;
        f.env.herdr.live_pane(pane, terminal);
        db::set_pane_typed(app.db(), &run.id).await.unwrap();
        let queued = db::ulid();
        sqlx::query(
            "INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at,awaits_idle,prompt_text)
             SELECT ?,conversation_id,'web','queued','pending',?,1,'Please reply with READY' FROM turns WHERE id=?",
        )
        .bind(&queued).bind(db::now()).bind(&f.turn).execute(app.db()).await.unwrap();

        {
            let lock = app.bot_lock(&run.bot_id).await;
            let _guard = lock.lock().await;
            crate::lifecycle::queue::flush_queued_locked(app, &run.bot_id).await.unwrap();
        }
        assert_eq!(crate::lifecycle::run_state::turn_status(app, &queued).await, "queued");

        assert!(settle_stale_working(app, &run).await.unwrap());
        assert_eq!(status(&f).await, "idle");
        assert_eq!(crate::lifecycle::queue::take_scheduled_flush_count(&run.bot_id), 1);

        let event = crate::herdr::Event {
            event: "pane.agent_status_changed".into(),
            data: json!({"pane_id": pane, "agent": "claude", "agent_status": "working"}),
        };
        crate::runners::events::handle_status(app, crate::config::LOCAL_HOST, "test", &event).await;
        assert_eq!(status(&f).await, "idle");
        assert!(db::in_flight_turn(app.db(), &run.id).await.unwrap().is_none());

        let reads = f.env.herdr.calls_to("pane.read").len();
        crate::reconcile::reconcile_host_locked(app, crate::config::LOCAL_HOST).await.unwrap();
        assert!(f.env.herdr.calls_to("pane.read").len() > reads);
        assert_eq!(status(&f).await, "idle");

        {
            let lock = app.bot_lock(&run.bot_id).await;
            let _guard = lock.lock().await;
            crate::lifecycle::queue::flush_queued_locked(app, &run.bot_id).await.unwrap();
        }
        let delivered = db::in_flight_turn(app.db(), &run.id).await.unwrap().unwrap();
        assert_eq!((delivered.id.as_str(), delivered.delivery.as_str()), (queued.as_str(), "ok"));
        let terminal = f.env.herdr.pane(pane).unwrap();
        assert_eq!(terminal.transcript.iter().filter(|line| line.contains("Please reply with READY")).count(), 1);
    }

    #[tokio::test]
    async fn a_real_spinner_after_settling_stale_working_is_still_reported_as_busy() {
        let f = fixture().await;
        let pane = f.run.pane_id.as_deref().unwrap();
        f.env.herdr.agents.lock().unwrap()[0]["agent_status"] = json!("working");
        let run = stale_working(&f, 10, &quoted_pane().render()).await;
        assert!(settle_stale_working(&f.env.app, &run).await.unwrap());
        f.env.herdr.set_screen(pane, BUSY);
        let event = crate::herdr::Event {
            event: "pane.agent_status_changed".into(),
            data: json!({"pane_id": pane, "agent": "claude", "agent_status": "working"}),
        };
        crate::runners::events::handle_status(&f.env.app, crate::config::LOCAL_HOST, "test", &event).await;
        assert_eq!(status(&f).await, "working");
    }

    #[tokio::test]
    async fn a_recent_tool_hook_keeps_stale_working_even_when_the_composer_looks_idle() {
        let f = fixture().await;
        let db = f.env.app.db();
        let run = stale_working(&f, 10, IDLE).await;
        let hook = json!({"run_id": run.id, "payload": {"hook_event_name": "PostToolUse"}});
        sqlx::query("INSERT INTO hook_events(id,bot_id,provider,source,body_json,received_at,processed_at)
            VALUES (?,?,'claude','http',?,?,?)")
            .bind(db::ulid()).bind(&run.bot_id).bind(hook.to_string()).bind(db::now()).bind(db::now())
            .execute(db).await.unwrap();
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap());
        assert_eq!(status(&f).await, "working");
    }

    #[tokio::test]
    async fn a_fresh_resumed_run_with_no_turns_stuck_at_working_by_redrawn_history_is_settled_to_idle() {
        let f = fixture().await;
        sqlx::query("DELETE FROM turns WHERE run_id=?").bind(&f.run.id).execute(f.env.app.db()).await.unwrap();
        sqlx::query("UPDATE runs SET agent_status='working' WHERE id=?").bind(&f.run.id).execute(f.env.app.db()).await.unwrap();
        sqlx::query("UPDATE runs SET agent_status_since=? WHERE id=?").bind(db::iso_in(-600)).bind(&f.run.id).execute(f.env.app.db()).await.unwrap();
        f.env.herdr.agents.lock().unwrap()[0]["agent_status"] = serde_json::json!("working");
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), &quoted_pane().render());
        no_background_jobs(&f.env.app, &f.run.id);
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        assert!(settle_stale_working(&f.env.app, &run).await.unwrap());
        assert_eq!(status(&f).await, "idle");
    }

    #[tokio::test]
    async fn the_sweep_leaves_blocked_herdr_or_background_jobs_alone() {
        let f = fixture().await;
        f.env.herdr.agents.lock().unwrap()[0]["agent_status"] = serde_json::json!("blocked");
        let run = stale_working(&f, 10, IDLE).await;
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap(), "herdr blocked must not settle to idle");
        f.env.herdr.agents.lock().unwrap()[0]["agent_status"] = serde_json::json!("working");
        let bg_screen = "● ok\n\n────────────────────────────────────────\n❯\n────────────────────────────────────────\n  2 background tasks · ↓ to manage\n";
        let run = stale_working(&f, 10, bg_screen).await;
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap(), "background jobs running must not settle to idle");
        assert_eq!(status(&f).await, "working");
    }

    #[tokio::test]
    async fn the_sweep_leaves_fresh_busy_or_in_flight_runs_alone() {
        let f = fixture().await;
        let run = stale_working(&f, 1, IDLE).await;
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap(), "not stale long enough");
        let run = stale_working(&f, 10, BUSY).await;
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap(), "spinner still on screen");
        let run = stale_working(&f, 10, IDLE).await;
        sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) SELECT ?,conversation_id,run_id,'web','in_flight','ok',? FROM turns WHERE id=?")
            .bind(db::ulid()).bind(db::now()).bind(&f.turn).execute(f.env.app.db()).await.unwrap();
        assert!(!settle_stale_working(&f.env.app, &run).await.unwrap(), "turn still in flight");
        assert_eq!(status(&f).await, "working");
    }

    #[tokio::test]
    async fn unknown_can_be_repaired_but_a_new_working_status_is_not_ours_to_restore() {
        let f = fixture().await;
        sqlx::query("UPDATE runs SET agent_status='unknown' WHERE id=?")
            .bind(&f.run.id)
            .execute(f.env.app.db())
            .await
            .unwrap();
        sample(&f, BUSY).await;
        assert_eq!(status(&f).await, "working");
        assert_eq!(
            f.env.herdr.agents.lock().unwrap()[0]["agent_status"],
            "done"
        );
        sqlx::query("UPDATE runs SET agent_status_since='2099-01-01T00:00:00Z' WHERE id=?")
            .bind(&f.run.id)
            .execute(f.env.app.db())
            .await
            .unwrap();
        complete(&f).await;
        finish(&f.env.app, &f.run.id, &f.turn).await.unwrap();
        assert_eq!(
            status(&f).await,
            "working",
            "a fresher writer owns this status now"
        );
    }

    #[tokio::test]
    async fn the_real_progress_poller_repairs_and_restores_the_run() {
        let f = fixture().await;
        crate::lifecycle::poller::arm_progress(&f.env.app, &f.run.id, &f.run.bot_id, &f.turn).await;
        assert!(tt::eventually!(status(&f).await == "working"));
        let reads = f.env.herdr.calls_to("pane.read").len();
        sqlx::query("UPDATE turns SET status='completed',completed_at=? WHERE id=?")
            .bind(db::now())
            .bind(&f.turn)
            .execute(f.env.app.db())
            .await
            .unwrap();
        assert!(tt::eventually!(
            f.env.herdr.calls_to("pane.read").len() >= reads + 2
        ));
        assert_eq!(
            status(&f).await,
            "working",
            "Stop alone cannot declare a still-busy pane idle"
        );
        f.env
            .herdr
            .set_screen(f.run.pane_id.as_deref().unwrap(), IDLE);
        assert!(tt::eventually!(status(&f).await == "idle"));
        assert!(tt::eventually!(!f
            .env
            .app
            .progress_pollers
            .lock()
            .await
            .contains_key(&f.run.id)));
    }

    #[tokio::test]
    async fn blocked_unknown_delivery_and_menus_do_not_become_working() {
        for state in ["blocked", "idle"] {
            let f = fixture().await;
            sqlx::query("UPDATE runs SET agent_status=? WHERE id=?")
                .bind(state)
                .bind(&f.run.id)
                .execute(f.env.app.db())
                .await
                .unwrap();
            if state == "idle" {
                sqlx::query("UPDATE turns SET delivery='unknown' WHERE id=?")
                    .bind(&f.turn)
                    .execute(f.env.app.db())
                    .await
                    .unwrap();
            }
            sample(&f, BUSY).await;
            assert_eq!(status(&f).await, state);
        }
        let f = fixture().await;
        let dialog = format!(
            "✻ Drizzling… (1m 24s · ↓ 6.2k tokens)\n{}",
            include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.287-bash-permission.txt")
        );
        assert!(menu(&dialog));
        sample(&f, &dialog).await;
        assert_eq!(status(&f).await, "idle");
    }

    #[tokio::test]
    async fn idle_text_and_quoted_activity_are_not_positive_evidence() {
        let f = fixture().await;
        let quoted = "❯ Work\n⏺ Example:\n  ✻ Drizzling… (1m 24s · ↓ 6.2k tokens)\n\n⏺ Done\n\n──────\n❯\n──────\n";
        for text in [IDLE, quoted] {
            sample(&f, text).await;
            assert_eq!(status(&f).await, "idle");
        }
        sample(&f, BUSY).await;
        complete(&f).await;
        f.env
            .herdr
            .set_screen(f.run.pane_id.as_deref().unwrap(), quoted);
        finish(&f.env.app, &f.run.id, &f.turn).await.unwrap();
        assert_eq!(
            status(&f).await,
            "idle",
            "quoted activity must not prevent restoration"
        );
    }

    #[tokio::test]
    async fn old_session_pane_host_generation_and_turn_snapshots_are_rejected() {
        for change in [
            "UPDATE runs SET native_session_id='new-session' WHERE id=?",
            "UPDATE runs SET herdr_session='other' WHERE id=?",
            "UPDATE runs SET pane_id='other-pane' WHERE id=?",
            "UPDATE runs SET host_generation=123 WHERE id=?",
        ] {
            let f = fixture().await;
            let stamp = Stamp::capture(&f.env.app, &f.run).await.unwrap();
            sqlx::query(change)
                .bind(&f.run.id)
                .execute(f.env.app.db())
                .await
                .unwrap();
            observe(&f.env.app, &f.client, &stamp, &f.turn, "claude", BUSY)
                .await
                .unwrap();
            assert_eq!(status(&f).await, "idle", "{change}");
        }
        let f = fixture().await;
        let stamp = Stamp::capture(&f.env.app, &f.run).await.unwrap();
        f.env
            .app
            .hosts
            .bump_generation_for_test(&f.client.fence.conn().name)
            .await;
        observe(&f.env.app, &f.client, &stamp, &f.turn, "claude", BUSY)
            .await
            .unwrap();
        assert_eq!(status(&f).await, "idle");

        let f = fixture().await;
        let stamp = Stamp::capture(&f.env.app, &f.run).await.unwrap();
        observe(
            &f.env.app,
            &f.client,
            &stamp,
            "another-turn",
            "claude",
            BUSY,
        )
        .await
        .unwrap();
        assert_eq!(status(&f).await, "idle");
    }

    #[tokio::test]
    async fn stop_between_snapshot_and_status_write_cannot_resurrect_working() {
        let f = fixture().await;
        let stamp = Stamp::capture(&f.env.app, &f.run).await.unwrap();
        let (app, turn) = (f.env.app.clone(), f.turn.clone());
        crate::race_point::arm(
            "observed_status_before_write",
            &f.run.id,
            move || async move {
                sqlx::query("UPDATE turns SET status='completed',completed_at=? WHERE id=?")
                    .bind(db::now())
                    .bind(turn)
                    .execute(app.db())
                    .await
                    .unwrap();
            },
        );
        observe(&f.env.app, &f.client, &stamp, &f.turn, "claude", BUSY)
            .await
            .unwrap();
        assert_eq!(status(&f).await, "idle");
    }

    #[tokio::test]
    async fn restoration_does_not_clobber_a_blocker_or_a_new_turn() {
        let f = fixture().await;
        sample(&f, BUSY).await;
        sqlx::query("UPDATE runs SET agent_status='blocked' WHERE id=?")
            .bind(&f.run.id)
            .execute(f.env.app.db())
            .await
            .unwrap();
        complete(&f).await;
        finish(&f.env.app, &f.run.id, &f.turn).await.unwrap();
        assert_eq!(status(&f).await, "blocked");

        let f = fixture().await;
        sample(&f, BUSY).await;
        complete(&f).await;
        let conv = db::conversation_id(f.env.app.db(), &f.run.bot_id)
            .await
            .unwrap();
        let next = db::ulid();
        sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'web','in_flight','ok',?)")
            .bind(&next).bind(conv).bind(&f.run.id).bind(db::now()).execute(f.env.app.db()).await.unwrap();
        finish(&f.env.app, &f.run.id, &f.turn).await.unwrap();
        assert_eq!(status(&f).await, "working");
        let run = db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap();
        let stamp = Stamp::capture(&f.env.app, &run).await.unwrap();
        observe(&f.env.app, &f.client, &stamp, &next, "claude", BUSY)
            .await
            .unwrap();
        sqlx::query("UPDATE turns SET status='completed',completed_at=? WHERE id=?")
            .bind(db::now())
            .bind(&next)
            .execute(f.env.app.db())
            .await
            .unwrap();
        finish(&f.env.app, &f.run.id, &f.turn).await.unwrap();
        assert_eq!(
            status(&f).await,
            "working",
            "old poller cannot erase the successor's ownership"
        );
        finish(&f.env.app, &f.run.id, &next).await.unwrap();
        assert_eq!(status(&f).await, "idle");
    }

    #[tokio::test]
    async fn pane_read_failure_does_not_publish_idle_and_database_failure_does_not_mark_busy() {
        let f = fixture().await;
        sample(&f, BUSY).await;
        complete(&f).await;
        f.env.herdr.fail_next("pane.read", tt::Fault::Refuse);
        assert!(finish(&f.env.app, &f.run.id, &f.turn).await.is_err());
        assert_eq!(status(&f).await, "working");
        finish(&f.env.app, &f.run.id, &f.turn).await.unwrap();
        assert_eq!(status(&f).await, "idle");

        let f = fixture().await;
        let stamp = Stamp::capture(&f.env.app, &f.run).await.unwrap();
        sqlx::query("ALTER TABLE turns RENAME TO turns_unreadable")
            .execute(f.env.app.db())
            .await
            .unwrap();
        assert!(
            observe(&f.env.app, &f.client, &stamp, &f.turn, "claude", BUSY)
                .await
                .is_err()
        );
        sqlx::query("ALTER TABLE turns_unreadable RENAME TO turns")
            .execute(f.env.app.db())
            .await
            .unwrap();
        assert_eq!(status(&f).await, "idle");
    }

    const TOOL_RUNNING: &str = include_str!("../../../../crates/am-lifecycle/src/lifecycle/answerable_fixtures/claude-false-blocked-tool-running.txt");
    const BASH_PERMISSION: &str = include_str!("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.287-bash-permission.txt");

    async fn set_status(f: &Fixture, status: &str) {
        sqlx::query("UPDATE runs SET agent_status=? WHERE id=?").bind(status).bind(&f.run.id)
            .execute(f.env.app.db()).await.unwrap();
    }

    async fn fresh(f: &Fixture) -> db::Run {
        db::run(f.env.app.db(), &f.run.id).await.unwrap().unwrap()
    }

    async fn settle_twice(f: &Fixture) -> bool {
        assert!(!settle_false_blocked(&f.env.app, &fresh(f).await).await.unwrap(), "第一次只計數、等下一次讀取確認");
        assert_eq!(status(f).await, "blocked");
        tokio::time::sleep(Duration::from_millis(1100)).await;
        settle_false_blocked(&f.env.app, &fresh(f).await).await.unwrap()
    }

    #[tokio::test]
    async fn a_blocked_run_whose_pane_has_nothing_to_answer_is_settled_after_two_reads() {
        let f = fixture().await;
        set_status(&f, "blocked").await;
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), TOOL_RUNNING);
        assert!(settle_twice(&f).await);
        assert_eq!(status(&f).await, "working");
        assert!(false_blocked_owned(&f.run.id));
    }

    #[tokio::test]
    async fn a_real_prompt_keeps_the_run_blocked() {
        let f = fixture().await;
        set_status(&f, "blocked").await;
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), BASH_PERMISSION);
        assert!(!settle_false_blocked(&f.env.app, &fresh(&f).await).await.unwrap());
        tokio::time::sleep(Duration::from_millis(1100)).await;
        assert!(!settle_false_blocked(&f.env.app, &fresh(&f).await).await.unwrap());
        assert_eq!(status(&f).await, "blocked");
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "__READ_ERROR__");
        settle_false_blocked(&f.env.app, &fresh(&f).await).await.unwrap();
        assert_eq!(status(&f).await, "blocked");
    }

    #[tokio::test]
    async fn a_prompt_that_shows_up_between_the_two_reads_cancels_the_settle() {
        let f = fixture().await;
        set_status(&f, "blocked").await;
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), TOOL_RUNNING);
        assert!(!settle_false_blocked(&f.env.app, &fresh(&f).await).await.unwrap());
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), BASH_PERMISSION);
        tokio::time::sleep(Duration::from_millis(1100)).await;
        assert!(!settle_false_blocked(&f.env.app, &fresh(&f).await).await.unwrap());
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), TOOL_RUNNING);
        assert!(!settle_false_blocked(&f.env.app, &fresh(&f).await).await.unwrap());
        assert_eq!(status(&f).await, "blocked");
    }

    #[tokio::test]
    async fn a_settled_run_goes_back_to_blocked_when_a_prompt_appears_and_herdr_stayed_silent() {
        let f = fixture().await;
        set_status(&f, "blocked").await;
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), TOOL_RUNNING);
        assert!(settle_twice(&f).await);
        assert_eq!(status(&f).await, "working");
        assert!(!reblock_if_prompt(&f.env.app, &fresh(&f).await).await.unwrap());
        assert_eq!(status(&f).await, "working");
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), BASH_PERMISSION);
        assert!(reblock_if_prompt(&f.env.app, &fresh(&f).await).await.unwrap());
        assert_eq!(status(&f).await, "blocked");
        assert!(!false_blocked_owned(&f.run.id));
    }

    #[tokio::test]
    async fn a_herdr_status_after_the_settle_wins_over_the_receipt() {
        let f = fixture().await;
        set_status(&f, "blocked").await;
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), TOOL_RUNNING);
        assert!(settle_twice(&f).await);
        set_status(&f, "idle").await;
        f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), BASH_PERMISSION);
        assert!(!reblock_if_prompt(&f.env.app, &fresh(&f).await).await.unwrap());
        assert_eq!(status(&f).await, "idle");
        assert!(!false_blocked_owned(&f.run.id));
    }

}
