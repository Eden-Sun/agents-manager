use super::*;
use crate::lifecycle::queue;
use crate::testing as tt;

const CLAUDE_IDLE: &str = "❯ Work\n⏺ Done\n✻ Cooked for 2s\n──────\n❯\n──────\n";
const CLAUDE_BUSY: &str = "❯ Work\n✻ Drizzling… (1m 24s · ↓ 6.2k tokens)\n──────\n❯\n──────\n";
const CODEX_IDLE: &str = "› Reply with PONG\n\n• PONG\n\n› \n\n  gpt-6.1-sol default · /tmp/x\n";
const CODEX_BUSY: &str = "› go\n\n• Working (12s • esc to interrupt)\n\n› \n\n  gpt-6.1-sol default · /tmp/x\n";
const GROK_IDLE: &str = "╭────────────────────────────────╮\n│ ❯                              │\n╰────────────────────────────────╯\n";
const AGY_IDLE: &str = "Antigravity CLI\n────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts · Gemini\n";
const AGY_BACKGROUND: &str = "Antigravity CLI\n────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts · 1 background tasks · /tasks\n";
const AGY_DEAD: &str = "Antigravity CLI\nWaiting for the fixture result\n^[[27u\n";

struct Fixture {
    env: tt::Env,
    run: db::Run,
}

fn set_jobs(env: &tt::Env, run_id: &str, n: u32) {
    crate::background_jobs::JobCounts::background_jobs(&env.app).lock().unwrap()
        .insert(run_id.to_string(), crate::background_jobs::Entry { n, since: None, stuck: false, notified: false });
}

impl Fixture {
    async fn new(kind: &str, status: &str, screen: &str) -> Self {
        let env = tt::env().await;
        let bot = tt::claude_bot(&env.app, &env.project_id, "recheck").await;
        sqlx::query("UPDATE bots SET kind=? WHERE id=?")
            .bind(kind)
            .bind(&bot.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        let id = tt::fake_run(&env.app, &bot.id).await;
        sqlx::query("UPDATE runs SET agent_status=?,terminal_id=? WHERE id=?")
            .bind(status)
            .bind(format!("terminal-{id}"))
            .bind(&id)
            .execute(&env.app.db)
            .await
            .unwrap();
        let run = db::run(&env.app.db, &id).await.unwrap().unwrap();
        env.herdr.agents.lock().unwrap().push(json!({
            "name": "agent", "agent": kind, "pane_id": run.pane_id, "agent_status": status, "terminal_id": run.terminal_id,
            "workspace_id": "ws-1", "tab_id": "tab-1",
        }));
        env.herdr
            .set_screen(run.pane_id.as_deref().unwrap(), screen);
        set_jobs(&env, &run.id, 0);
        Self { env, run }
    }

    async fn turn(&self, status: &str, delivery: &str, retries: i64) -> String {
        let id = db::ulid();
        let run = (status != "queued").then_some(&self.run.id);
        let conv = db::conversation_id(&self.env.app.db, &self.run.bot_id)
            .await
            .unwrap();
        sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at,flush_retries,awaits_idle)
            VALUES(?,?,?,'web',?,?,?,?,?)")
            .bind(&id).bind(conv).bind(run).bind(status).bind(delivery).bind(db::now())
            .bind(retries).bind(i64::from(status == "queued")).execute(&self.env.app.db).await.unwrap();
        id
    }

    async fn check(&self) -> Value {
        let value = recheck_status(State(self.env.app.clone()), Path(self.run.bot_id.clone()))
            .await
            .unwrap()
            .0;
        serde_json::to_value(value).unwrap()
    }

    async fn check_past_a_busy_lock(&self) -> Value {
        for _ in 0..40 {
            match recheck_status(State(self.env.app.clone()), Path(self.run.bot_id.clone())).await {
                Ok(value) => return serde_json::to_value(value.0).unwrap(),
                Err(err) => {
                    let text = format!("{err:?}");
                    assert!(text.contains("recheck_busy"), "{text}");
                    tokio::time::sleep(std::time::Duration::from_millis(50)).await;
                }
            }
        }
        panic!("the bot lock stayed held for two seconds");
    }

    async fn rows(&self) -> Vec<String> {
        sqlx::query_scalar(
            "SELECT 'turn '||id||' '||status||' '||delivery||' '||COALESCE(completed_at,'-')||' '||COALESCE(delivered_at,'-')||' '||flush_retries FROM turns
             UNION ALL SELECT 'message '||id||' '||role||' '||content FROM messages ORDER BY 1",
        )
        .fetch_all(&self.env.app.db)
        .await
        .unwrap()
    }

    async fn stop_hook(&self, text: &str) {
        let body = crate::hookrecv::HookBody {
            bot_id: self.run.bot_id.clone(),
            provider: "claude".into(),
            run_id: Some(self.run.id.clone()),
            received_at: Some(db::now()),
            payload: json!({"hook_event_name":"Stop","session_id":"session-1","last_assistant_message":text}),
            truncated: false,
        };
        crate::hook_inbox::accept(&self.env.app.db, &body, crate::hook_inbox::Source::Http).await.unwrap();
    }

    async fn turn_status(&self, id: &str) -> String {
        sqlx::query_scalar("SELECT status FROM turns WHERE id=?")
            .bind(id)
            .fetch_one(&self.env.app.db)
            .await
            .unwrap()
    }

    fn assert_no_keys(&self) {
        let methods = self.env.herdr.methods();
        assert!(
            methods.iter().filter(|m| m.as_str() == "pane.get").count() >= 2,
            "{methods:?}"
        );
        assert!(
            methods.iter().all(|m| !matches!(
                m.as_str(),
                "pane.send_text"
                    | "pane.send_keys"
                    | "agent.prompt"
                    | "agent.stop"
                    | "agent.start"
                    | "pane.close"
            )),
            "{methods:?}"
        );
    }

    async fn composer_warning(&self) -> bool {
        let state = state_json(&self.env.app).await.unwrap();
        state["projects"]
            .as_array()
            .unwrap()
            .iter()
            .flat_map(|p| p["bots"].as_array().unwrap())
            .find(|b| b["id"] == self.run.bot_id)
            .unwrap()["run"]["composer_unreadable"]
            .as_bool()
            .unwrap()
    }
}

#[tokio::test]
async fn recheck_status_reads_four_terminal_composers() {
    for (kind, screen) in [
        ("claude", CLAUDE_IDLE),
        ("codex", CODEX_IDLE),
        ("grok", GROK_IDLE),
        ("agy", AGY_IDLE),
    ] {
        let f = Fixture::new(kind, "idle", screen).await;
        let result = f.check().await;
        assert_eq!(result["outcome"], "idle", "{kind}: {result}");
        assert_eq!(result["changed"]["status"], false);
        f.assert_no_keys();
    }
}

#[tokio::test]
async fn recheck_never_writes_turns_or_messages_itself() {
    for (kind, status, screen, outcome) in [
        ("claude", "idle", CLAUDE_IDLE, "turn_open"),
        ("claude", "working", CLAUDE_BUSY, "working"),
        ("claude", "working", CLAUDE_IDLE, "turn_open"),
        ("codex", "idle", CODEX_IDLE, "turn_open"),
        ("codex", "blocked", CODEX_IDLE, "turn_open"),
        ("grok", "idle", GROK_IDLE, "turn_open"),
        ("grok", "unknown", GROK_IDLE, "turn_open"),
        ("agy", "idle", AGY_IDLE, "turn_open"),
        ("agy", "idle", AGY_BACKGROUND, "background"),
        ("agy", "idle", AGY_DEAD, "unreadable"),
    ] {
        let f = Fixture::new(kind, status, screen).await;
        let flight = f.turn("in_flight", "ok", 0).await;
        f.turn("queued", "pending", 0).await;
        let before = f.rows().await;
        for _ in 0..2 {
            let result = f.check().await;
            assert_eq!(result["outcome"], outcome, "{kind} {status}: {result}");
            assert_eq!(result["turn_id"], flight.as_str());
            assert_eq!(result["changed"]["turn"], false);
            assert_eq!(result["queued_scheduled"], false);
        }
        assert_eq!(f.rows().await, before, "{kind} {status}");
        f.assert_no_keys();
    }
}

#[tokio::test]
async fn recheck_lets_the_inbox_worker_settle_a_stop_that_is_already_stored() {
    let f = Fixture::new("claude", "idle", CLAUDE_IDLE).await;
    let flight = f.turn("in_flight", "ok", 0).await;
    f.stop_hook("Done").await;
    let before = f.rows().await;
    let waiting = f.check().await;
    assert_eq!(waiting["reason"], "hook_activity", "{waiting}");
    assert_eq!(f.rows().await, before);

    let (settled, ()) = tokio::join!(f.check(), async {
        tokio::time::sleep(std::time::Duration::from_millis(150)).await;
        crate::runners::hook_inbox::spawn_worker(f.env.app.clone());
    });
    assert_eq!(settled["outcome"], "idle", "{settled}");
    assert_eq!(settled["changed"]["turn"], true);
    assert_eq!(f.turn_status(&flight).await, "completed");
    let after = f.rows().await;
    assert_eq!(after.iter().filter(|r| r.contains(" assistant Done")).count(), 1, "{after:?}");
    assert_eq!(f.check().await["outcome"], "idle");
    assert_eq!(f.rows().await, after);
    f.env.app.shutdown.cancel();
}

#[tokio::test]
async fn recheck_leaves_a_stop_that_arrives_while_it_reads_the_screen() {
    let f = Fixture::new("claude", "idle", CLAUDE_IDLE).await;
    f.turn("in_flight", "ok", 0).await;
    let before = f.rows().await;
    let (app, bot) = (f.env.app.clone(), f.run.bot_id.clone());
    crate::race_point::arm("recheck_after_first_sample", &f.run.id, move || async move {
        sqlx::query("INSERT INTO hook_events(id,bot_id,provider,source,body_json,received_at,processed_at) VALUES(?,?,'claude','http','{}',?,?)")
            .bind(db::ulid()).bind(bot).bind(db::iso_in(-120)).bind(db::iso_in(-60))
            .execute(&app.db).await.unwrap();
    });
    let result = f.check().await;
    assert_eq!(result["reason"], "hook_activity", "{result}");
    assert_eq!(f.rows().await, before);
}

#[tokio::test]
async fn recheck_corrects_a_stale_working_lamp_through_reconcile() {
    let f = Fixture::new("codex", "idle", CODEX_IDLE).await;
    sqlx::query("UPDATE runs SET agent_status='working' WHERE id=?").bind(&f.run.id).execute(&f.env.app.db).await.unwrap();
    f.turn("queued", "pending", 0).await;
    let before = f.rows().await;
    let result = f.check().await;
    assert_eq!(result["outcome"], "idle", "{result}");
    assert_eq!(result["before"]["agent_status"], "working");
    assert_eq!(result["after"]["agent_status"], "idle");
    assert_eq!(result["changed"]["status"], true);
    assert_eq!(result["queued_scheduled"], true);
    assert!(queue::take_scheduled_flush_count(&f.run.bot_id) > 0);
    assert_eq!(f.rows().await, before);
    f.assert_no_keys();
}

#[tokio::test]
async fn recheck_does_not_wake_the_queue_without_idle_evidence() {
    for (kind, status, screen) in [
        ("codex", "blocked", CODEX_IDLE),
        ("grok", "unknown", GROK_IDLE),
        ("agy", "blocked", AGY_IDLE),
        ("claude", "unknown", CLAUDE_IDLE),
        ("claude", "working", CLAUDE_IDLE),
        ("claude", "working", CLAUDE_BUSY),
    ] {
        let f = Fixture::new(kind, status, screen).await;
        f.turn("queued", "pending", 0).await;
        let result = f.check().await;
        assert_eq!(result["outcome"], "working", "{kind} {status}: {result}");
        assert_eq!(queue::take_scheduled_flush_count(&f.run.bot_id), 0, "{kind} {status}");
    }
    let f = Fixture::new("claude", "idle", CLAUDE_IDLE).await;
    crate::background_jobs::JobCounts::background_jobs(&f.env.app).lock().unwrap().remove(&f.run.id);
    assert_eq!(f.check().await["reason"], "status_unconfirmed");
    set_jobs(&f.env, &f.run.id, 2);
    let background = f.check().await;
    assert_eq!(background["outcome"], "background", "{background}");
    assert_eq!(background["background_jobs"], 2);
}

#[tokio::test]
async fn recheck_respects_agy_live_state() {
    for (state, tasks, pending, confirm, outcome) in [
        ("tool_use", 0, 0, false, "working"),
        ("idle", 2, 0, false, "background"),
        ("idle", 0, 0, true, "working"),
        ("idle", 0, 1, false, "working"),
    ] {
        let f = Fixture::new("agy", "idle", AGY_IDLE).await;
        f.turn("queued", "pending", 0).await;
        lifecycle::agy_busy::note_statusline(&f.run.id, Some(state), tasks, pending, confirm);
        let live = lifecycle::agy_busy::live_state(&f.run.id);
        let result = f.check().await;
        assert_eq!(result["outcome"], outcome, "{state} {tasks} {pending} {confirm}: {result}");
        assert_eq!(lifecycle::agy_busy::live_state(&f.run.id), live);
        assert_eq!(result["queued_scheduled"], false);
    }
    let f = Fixture::new("agy", "idle", AGY_IDLE).await;
    let flight = f.turn("in_flight", "ok", 0).await;
    lifecycle::agy_busy::mark_not_idle(&f.run.id, &flight);
    assert_eq!(f.check().await["outcome"], "working");
    assert!(lifecycle::agy_busy::holds(&f.run.id, &flight));
}

#[tokio::test]
async fn recheck_keeps_the_agy_not_idle_evidence_while_the_status_stays_working() {
    let f = Fixture::new("agy", "working", AGY_IDLE).await;
    let flight = f.turn("in_flight", "ok", 0).await;
    f.turn("queued", "pending", 0).await;
    lifecycle::agy_busy::mark_not_idle(&f.run.id, &flight);
    let before = f.rows().await;
    for _ in 0..2 {
        assert!(lifecycle::agy_busy::holds(&f.run.id, &flight));
        let result = f.check().await;
        assert_eq!(result["outcome"], "working", "{result}");
    }
    tokio::time::sleep(std::time::Duration::from_millis(200)).await;
    assert!(lifecycle::agy_busy::holds(&f.run.id, &flight));
    assert_eq!(f.rows().await, before);
    assert_eq!(queue::take_scheduled_flush_count(&f.run.bot_id), 0);
    f.assert_no_keys();

    let (start, threshold) = (std::time::Instant::now(), std::time::Duration::from_secs(300));
    let sweep = |secs| lifecycle::stuck_turns::sweep_at(&f.env.app, None, start + std::time::Duration::from_secs(secs), threshold);
    assert!(sweep(0).await.is_empty());
    sqlx::query("UPDATE runs SET agent_status='idle' WHERE id=?").bind(&f.run.id).execute(&f.env.app.db).await.unwrap();
    assert!(sweep(1).await.is_empty());
    assert!(sweep(700).await.is_empty(), "沒有新的正向證據，等多久都不收");
    assert_eq!(f.turn_status(&flight).await, "in_flight");
    assert!(lifecycle::agy_busy::note_statusline_at(&f.run.id, Some("idle"), 0, 0, false, Some(chrono::Utc::now())));
    assert_eq!(sweep(1000).await, vec![flight.clone()]);
    assert_ne!(f.turn_status(&flight).await, "in_flight");
}

#[tokio::test]
async fn recheck_does_not_pin_an_earlier_interrupt_on_the_turn_in_flight() {
    let f = Fixture::new("codex", "working", CODEX_BUSY).await;
    let app = &f.env.app;
    let session = "01a18888-0000-7000-8000-000000002272";
    let home = app.data_dir.join("recheck-codex-home");
    let dir = home.join("sessions/2026/12/03");
    std::fs::create_dir_all(&dir).unwrap();
    let user = |content: Value| json!({"type":"response_item","payload":{"type":"message","role":"user","content":content}}).to_string();
    let log = [
        user(json!([{"type":"input_text","text":"go"}])),
        json!({"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}).to_string(),
        user(json!([{"type":"input_text","text":"go"},{"type":"input_image","image_url":"data:image/png;base64,AA=="}])),
    ];
    std::fs::write(dir.join(format!("rollout-2026-12-03T01-00-00-{session}.jsonl")), log.join("\n") + "\n").unwrap();
    sqlx::query("UPDATE bots SET env_json=? WHERE id=?")
        .bind(json!({"CODEX_HOME": home.to_string_lossy()}).to_string()).bind(&f.run.bot_id).execute(&app.db).await.unwrap();
    sqlx::query("UPDATE runs SET native_session_id=? WHERE id=?").bind(session).bind(&f.run.id).execute(&app.db).await.unwrap();
    let flight = f.turn("in_flight", "ok", 0).await;
    sqlx::query("UPDATE turns SET prompt_text='go' WHERE id=?").bind(&flight).execute(&app.db).await.unwrap();
    let bot = db::bot(&app.db, &f.run.bot_id).await.unwrap().unwrap();
    let run = db::run(&app.db, &f.run.id).await.unwrap().unwrap();
    assert!(lifecycle::interrupt_grace::log_interrupted_after(app, &bot, &run, &["go".to_string()]).await);

    let before = f.rows().await;
    let poller = || async { app.progress_pollers.lock().await.get(&f.run.id).map(|h| h.id()) };
    f.check().await;
    let armed = poller().await;
    assert!(armed.is_some());
    f.check().await;
    assert_eq!(poller().await, armed);
    assert_eq!(f.turn_status(&flight).await, "in_flight");
    assert_eq!(f.rows().await, before);
    f.assert_no_keys();
}

#[tokio::test]
async fn recheck_leaves_an_unproven_delivery_without_a_poller() {
    let f = Fixture::new("claude", "working", CLAUDE_BUSY).await;
    f.turn("in_flight", "pending", 0).await;
    let before = f.rows().await;
    f.check().await;
    assert!(f.env.app.progress_pollers.lock().await.is_empty());
    assert_eq!(f.rows().await, before);
}

#[tokio::test]
async fn recheck_ignores_the_status_of_another_terminal_on_a_reused_pane() {
    let f = Fixture::new("claude", "idle", CLAUDE_IDLE).await;
    {
        let mut agents = f.env.herdr.agents.lock().unwrap();
        agents[0]["agent"] = json!("grok");
        agents[0]["terminal_id"] = json!("another-terminal");
        agents[0]["agent_status"] = json!("working");
        agents[0]["agent_session"] = json!({"agent": "grok", "kind": "id", "value": "another-session"});
    }
    sqlx::query("UPDATE runs SET native_session_id='session-1' WHERE id=?").bind(&f.run.id).execute(&f.env.app.db).await.unwrap();
    f.turn("queued", "pending", 0).await;
    let before = f.rows().await;
    for _ in 0..2 {
        let result = f.check().await;
        assert_eq!(result["reason"], "pane_identity_unconfirmed", "{result}");
        assert_eq!(result["after"]["agent_status"], "idle");
        tokio::time::sleep(std::time::Duration::from_millis(60)).await;
    }
    assert_eq!(f.rows().await, before);
    assert_eq!(queue::take_scheduled_flush_count(&f.run.bot_id), 0);
    assert!(f.env.app.fallback_timers.lock().await.is_empty());
    f.assert_no_keys();
}

#[tokio::test]
async fn recheck_does_not_release_an_idle_only_prompt_while_codex_is_unknown() {
    for (status, launching, after) in [("working", false, "idle"), ("blocked", false, "idle"), ("working", true, "unknown"), ("blocked", true, "unknown")] {
        let f = Fixture::new("codex", "unknown", CODEX_IDLE).await;
        f.env.herdr.agents.lock().unwrap()[0]["launch_pending"] = json!(launching);
        sqlx::query("UPDATE runs SET agent_status=? WHERE id=?").bind(status).bind(&f.run.id).execute(&f.env.app.db).await.unwrap();
        f.turn("queued", "pending", 0).await;
        let before = f.rows().await;
        for _ in 0..2 {
            let result = f.check_past_a_busy_lock().await;
            assert_eq!(result["reason"], "status_unconfirmed", "{result}");
            assert_eq!(result["after"]["agent_status"], after, "{status} {launching}");
            assert_eq!(result["queued_scheduled"], false);
            tokio::time::sleep(std::time::Duration::from_millis(60)).await;
        }
        assert_eq!(queue::take_scheduled_flush_count(&f.run.bot_id), 0);
        assert!(f.env.app.fallback_timers.lock().await.is_empty());
        assert_eq!(f.rows().await, before);
        f.assert_no_keys();
    }
}

#[tokio::test]
async fn recheck_rearms_a_missing_poller_once() {
    let f = Fixture::new("claude", "working", CLAUDE_BUSY).await;
    let flight = f.turn("in_flight", "ok", 0).await;
    let poller = || async { f.env.app.progress_pollers.lock().await.get(&f.run.id).map(|h| h.id()) };
    f.check().await;
    let armed = poller().await;
    assert!(armed.is_some());
    f.check().await;
    assert_eq!(poller().await, armed);
    assert_eq!(f.turn_status(&flight).await, "in_flight");
}

#[tokio::test]
async fn unlocking_from_the_notice_only_touches_the_diagnosed_turn() {
    let f = Fixture::new("claude", "idle", CLAUDE_IDLE).await;
    let first = f.turn("completed", "ok", 0).await;
    let second = f.turn("in_flight", "ok", 0).await;
    let other = f.turn("failed", "unknown", 0).await;
    let before = f.rows().await;
    let abort = |run: Option<&str>, turn: Option<&str>| {
        let q = AbortQuery { expected_run_id: run.map(str::to_string), expected_turn_id: turn.map(str::to_string) };
        abort_bot(State(f.env.app.clone()), Path(f.run.bot_id.clone()), Query(q))
    };
    let run = f.run.id.as_str();
    for (run, turn) in [(run, first.as_str()), ("another-run", second.as_str())] {
        let error = abort(Some(run), Some(turn)).await.err().unwrap();
        assert!(matches!(error, LcError::Conflict(body) if body["reason"] == "abort_target_changed"));
    }
    assert!(matches!(abort(Some(run), None).await, Err(LcError::Bad(_))));
    assert!(matches!(abort(None, Some(&second)).await, Err(LcError::Bad(_))));
    assert_eq!(f.rows().await, before);
    assert!(f.env.herdr.methods().is_empty());

    abort(Some(run), Some(&second)).await.unwrap();
    assert_eq!(f.turn_status(&second).await, "failed");
    let delivery = || sqlx::query_scalar::<_, String>("SELECT delivery FROM turns WHERE id=?").bind(&other).fetch_one(&f.env.app.db);
    assert_eq!(delivery().await.unwrap(), "unknown");
    assert!(f.env.herdr.methods().iter().any(|m| m.contains("send_keys")), "{:?}", f.env.herdr.methods());
    abort(None, None).await.unwrap();
    assert_eq!(delivery().await.unwrap(), "failed");
}

#[tokio::test]
async fn recheck_reports_a_failed_screen_read_as_unavailable() {
    let f = Fixture::new("claude", "idle", CLAUDE_IDLE).await;
    f.turn("in_flight", "ok", 0).await;
    let before = f.rows().await;
    for _ in 0..40 {
        f.env.herdr.fail_next("pane.read", tt::Fault::DropBefore);
    }
    let error = recheck_status(State(f.env.app.clone()), Path(f.run.bot_id.clone())).await.err().unwrap();
    assert!(matches!(error, LcError::Unavailable(body) if body["error"] == "recheck_host_unavailable"));
    assert_eq!(f.rows().await, before);
}

#[tokio::test]
async fn recheck_leaves_a_missing_pane_to_reconcile() {
    let f = Fixture::new("claude", "idle", CLAUDE_IDLE).await;
    f.env.herdr.agents.lock().unwrap().clear();
    let result = f.check().await;
    assert_eq!(result["outcome"], "pane_gone", "{result}");
    assert_eq!(result["suggest"].as_str(), (result["after"]["state"] == "running").then_some("restart"));
}

#[tokio::test]
async fn recheck_does_not_accept_truncated_screens() {
    let f = Fixture::new("codex", "idle", CODEX_IDLE).await;
    f.env.herdr.live_pane(
        f.run.pane_id.as_deref().unwrap(),
        tt::LivePane { codex: true, long_history: true, ..Default::default() },
    );
    let result = f.check().await;
    assert_eq!(result["reason"], "incomplete_screen", "{result}");
    assert!(result.get("screen_summary").is_none());
}

#[tokio::test]
async fn macos_local_recheck_collects_the_remote_spool_first_and_stops_when_the_host_is_gone() {
    let f = Fixture::new("codex", "idle", CODEX_IDLE).await;
    f.turn("in_flight", "ok", 0).await;
    let host = format!("recheck-{}", &db::ulid()[16..]);
    let conn = f.env.app.hosts
        .insert_remote_for_test(crate::config::HostCfg {
            name: host.clone(),
            ssh: "unused".into(),
            herdr_session: "test".into(),
            ..Default::default()
        })
        .await;
    sqlx::query("UPDATE projects SET host=? WHERE id=?").bind(&host).bind(&f.env.project_id)
        .execute(&f.env.app.db).await.unwrap();
    let before = f.rows().await;
    let check = || recheck_status(State(f.env.app.clone()), Path(f.run.bot_id.clone()));
    let unavailable = |e: LcError| matches!(e, LcError::Unavailable(body) if body["error"] == "recheck_host_unavailable");
    assert!(unavailable(check().await.err().unwrap()));

    conn.connected.store(true, std::sync::atomic::Ordering::SeqCst);
    let scripts = Arc::new(std::sync::Mutex::new(0));
    let seen = scripts.clone();
    crate::hosts::set_ssh_fake(&host, move |_| {
        *seen.lock().unwrap() += 1;
        anyhow::bail!("connection lost")
    });
    assert!(unavailable(check().await.err().unwrap()));
    assert!(*scripts.lock().unwrap() > 0);
    assert_eq!(f.rows().await, before);
    assert!(f.env.herdr.methods().is_empty());
}

#[tokio::test]
async fn recheck_status_shows_dead_tui_and_clears_warning_after_recovery() {
    let f = Fixture::new("agy", "idle", AGY_DEAD).await;
    let failed = f
        .turn("in_flight", "pending", queue::QUEUE_RETRY_LIMIT)
        .await;
    let conv = db::conversation_id(&f.env.app.db, &f.run.bot_id)
        .await
        .unwrap();
    queue::put_back(
        &f.env.app,
        &f.run.bot_id,
        &conv,
        &failed,
        "composer_unreadable",
        "",
    )
    .await
    .unwrap();
    assert!(f.composer_warning().await);
    let result = f.check().await;
    assert_eq!(result["outcome"], "unreadable", "{result}");
    assert_eq!(result["suggest"], "restart");
    assert_eq!(result["screen_summary"][2], "^[[27u");
    assert_eq!(result["changed"]["status"], false);
    assert!(f.composer_warning().await);
    let messages =
        sqlx::query_scalar::<_, String>("SELECT content FROM messages WHERE conversation_id=?")
            .bind(&conv)
            .fetch_all(&f.env.app.db)
            .await
            .unwrap();
    assert!(messages.iter().all(|msg| !msg.contains("^[[27u")));
    f.env
        .herdr
        .set_screen(f.run.pane_id.as_deref().unwrap(), AGY_IDLE);
    let result = f.check().await;
    assert_eq!(result["outcome"], "idle", "{result}");
    assert_eq!(result["changed"]["composer_warning"], true);
    assert!(!f.composer_warning().await);

    let failed = f
        .turn("in_flight", "pending", queue::QUEUE_RETRY_LIMIT)
        .await;
    queue::put_back(
        &f.env.app,
        &f.run.bot_id,
        &conv,
        &failed,
        "composer_unreadable",
        "",
    )
    .await
    .unwrap();
    assert!(f.composer_warning().await);
    let delivered = f.turn("in_flight", "pending", 0).await;
    let record = crate::lifecycle::DeliveryRecord {
        stored: "ok",
        verified: true,
        auto_resend: false,
    };
    crate::lifecycle::s6_ports::OwedDeliveryServices::mark_delivery(
        &f.env.app,
        &delivered,
        record,
        &db::now(),
    )
    .await
    .unwrap();
    assert!(!f.composer_warning().await);
    f.assert_no_keys();
}

#[tokio::test]
async fn recheck_status_reports_drafts_and_permissions_without_changes() {
    let f = Fixture::new("claude", "idle", "──────\n❯ draft\n──────\n").await;
    let draft = f.check().await;
    assert_eq!(draft["outcome"], "draft", "{draft}");
    assert_eq!(draft["changed"]["status"], false);
    f.env.herdr.set_screen(f.run.pane_id.as_deref().unwrap(), "────────────────────────────────\n Bash command\n echo fixture\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n Esc to cancel\n");
    let blocked = f.check().await;
    assert_eq!(blocked["outcome"], "blocked", "{blocked}");
    assert_eq!(blocked["after"]["agent_status"], "idle");
    assert!(crate::blocked_reason::of(&f.run.id).is_none());
    f.assert_no_keys();
}

#[tokio::test]
async fn recheck_status_rejects_api_bots_inactive_runs_and_parallel_calls() {
    let f = Fixture::new("claude", "idle", CLAUDE_IDLE).await;
    let lock = f.env.app.bot_lock(&f.run.bot_id).await;
    let guard = lock.lock().await;
    let check = || recheck_status(State(f.env.app.clone()), Path(f.run.bot_id.clone()));
    assert!(
        matches!(check().await.err().unwrap(), LcError::Conflict(body) if body["reason"] == "recheck_busy")
    );
    drop(guard);
    sqlx::query("UPDATE runs SET state='stopped' WHERE id=?")
        .bind(&f.run.id)
        .execute(&f.env.app.db)
        .await
        .unwrap();
    assert!(
        matches!(check().await.err().unwrap(), LcError::Conflict(body) if body["reason"] == "no_active_run")
    );
    sqlx::query("UPDATE bots SET kind='claude-api' WHERE id=?")
        .bind(&f.run.bot_id)
        .execute(&f.env.app.db)
        .await
        .unwrap();
    assert!(
        matches!(check().await.err().unwrap(), LcError::Unprocessable(body) if body["error"] == "recheck_requires_terminal")
    );
    assert!(f.env.herdr.methods().is_empty());
}

#[tokio::test]
async fn recheck_status_does_not_read_a_pane_with_missing_identity() {
    let f = Fixture::new("claude", "idle", CLAUDE_IDLE).await;
    f.env.herdr.agents.lock().unwrap()[0]["terminal_id"] = Value::Null;
    let result = f.check().await;
    assert_ne!(result["outcome"], "idle", "{result}");
    assert!(result.get("screen_summary").is_none(), "{result}");
    assert!(!f.env.herdr.methods().iter().any(|m| m == "pane.read"));
}

#[tokio::test]
async fn recheck_recovery_rejects_an_already_replaced_run_before_stop() {
    let f = Fixture::new("claude", "idle", CLAUDE_IDLE).await;
    let diagnosis = f.check().await;
    sqlx::query("UPDATE runs SET state='exited',ended_at=? WHERE id=?")
        .bind(db::now())
        .bind(&f.run.id)
        .execute(&f.env.app.db)
        .await
        .unwrap();
    let replacement = tt::fake_run(&f.env.app, &f.run.bot_id).await;
    let opts: StartQuery = serde_json::from_value(json!({
        "resume": "native", "expected_run_id": diagnosis["run_id"],
    }))
    .unwrap();
    let result = restart_bot(
        State(f.env.app.clone()),
        Path(f.run.bot_id.clone()),
        Query(opts),
    )
    .await;
    assert!(
        matches!(result, Err(LcError::Conflict(body)) if body["reason"] == "restart_run_changed")
    );
    assert!(
        !f.env
            .herdr
            .methods()
            .iter()
            .any(|method| method == "pane.close")
    );
    assert_eq!(
        db::active_run(&f.env.app.db, &f.run.bot_id)
            .await
            .unwrap()
            .unwrap()
            .id,
        replacement
    );
}

#[tokio::test]
async fn recheck_recovery_refuses_an_unresumable_run_without_stopping_it() {
    let f = Fixture::new("claude", "idle", CLAUDE_IDLE).await;
    sqlx::query(
        "INSERT INTO runs(id,bot_id,state,agent_status,native_session_id,started_at,ended_at)
        VALUES(?,?,'exited','idle','older-session',?,?)",
    )
    .bind(db::ulid())
    .bind(&f.run.bot_id)
    .bind(db::iso_in(-120))
    .bind(db::iso_in(-60))
    .execute(&f.env.app.db)
    .await
    .unwrap();
    let opts = StartQuery {
        resume: Some("native".to_string()),
        expected_run_id: Some(f.run.id.clone()),
        ..Default::default()
    };
    let result = restart_bot(
        State(f.env.app.clone()),
        Path(f.run.bot_id.clone()),
        Query(opts),
    )
    .await;
    assert!(matches!(result, Err(LcError::Conflict(body)) if body["reason"] == "cannot_resume"));
    assert!(f.env.herdr.methods().is_empty());
    assert_eq!(
        db::active_run(&f.env.app.db, &f.run.bot_id)
            .await
            .unwrap()
            .unwrap()
            .id,
        f.run.id
    );
}

#[tokio::test]
async fn the_stored_hold_check_agrees_with_the_poller_and_writes_nothing() {
    let f = Fixture::new("agy", "idle", AGY_IDLE).await;
    let flight = f.turn("in_flight", "ok", 0).await;
    sqlx::query("UPDATE runs SET status_json=? WHERE id=?")
        .bind(r#"{"agent_state":"working","task_count":0,"pending_input_count":0,"tool_confirmation_pending":false}"#)
        .bind(&f.run.id)
        .execute(&f.env.app.db)
        .await
        .unwrap();
    let run = db::run(&f.env.app.db, &f.run.id).await.unwrap().unwrap();
    let before = f.rows().await;
    assert!(lifecycle::agy_busy::is_held_stored(&f.env.app.db, &run, &flight).await.unwrap(), "statusLine 還在工作，即使沒有 not_idle_at 也要算忙");
    assert!(lifecycle::agy_busy::live_state(&run.id).is_none(), "唯讀：不接回記憶體");
    assert_eq!(f.rows().await, before, "唯讀：不寫任何列");

    sqlx::query("UPDATE runs SET status_json=? WHERE id=?")
        .bind(r#"{"agent_state":"idle","task_count":0,"pending_input_count":0,"tool_confirmation_pending":false,"agm_state_at":"2026-12-03T10:00:00.000Z"}"#)
        .bind(&f.run.id)
        .execute(&f.env.app.db)
        .await
        .unwrap();
    let idle = db::run(&f.env.app.db, &f.run.id).await.unwrap().unwrap();
    assert!(!lifecycle::agy_busy::is_held_stored(&f.env.app.db, &idle, &flight).await.unwrap(), "沒有 not_idle_at、statusLine 是閒置：不算忙");
}
