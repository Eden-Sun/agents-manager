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

fn muse_at(offset_ms: i64) -> String {
    db::iso_at(chrono::Utc::now() + chrono::Duration::milliseconds(offset_ms))
}

async fn receive_at(app: &Arc<App>, bot: &str, payload: Value, at: &str, process: bool) -> bool {
    let body = HookBody {
        bot_id: bot.into(),
        provider: "muse".into(),
        payload,
        received_at: Some(at.into()),
        truncated: false,
        run_id: None,
    };
    if !crate::hook_inbox::accept(&app.db, &body, crate::hook_inbox::Source::Spool).await.unwrap().is_new() {
        return false;
    }
    if process {
        let (id, json): (String, String) = sqlx::query_as("SELECT id, body_json FROM hook_events WHERE bot_id=? ORDER BY rowid DESC LIMIT 1")
            .bind(bot).fetch_one(&app.db).await.unwrap();
        crate::hookrecv::process_for(app, &serde_json::from_str::<HookBody>(&json).unwrap(), Some(&id)).await.unwrap();
    }
    true
}

fn submit_for(session: &str, prompt_id: &str, prompt: &str) -> Value {
    json!({"hook_event_name":"UserPromptSubmit","session_id":session,"turn_id":prompt_id,"prompt":prompt})
}

fn stop_for(session: &str, prompt_id: &str, reply: &str) -> Value {
    json!({"hook_event_name":"Stop","session_id":session,"turn_id":prompt_id,"last_assistant_message":reply})
}

async fn sent_turn(app: &Arc<App>, bot: &str, run: &str, prompt: &str, delivered: &str) -> String {
    let id = db::ulid();
    let conv = db::conversation_id(&app.db, bot).await.unwrap();
    sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,prompt_text,created_at,delivered_at) VALUES(?,?,?,'web','in_flight','ok',?,?,?)")
        .bind(&id).bind(conv).bind(run).bind(prompt).bind(delivered).bind(delivered).execute(&app.db).await.unwrap();
    id
}

async fn fallback(app: &Arc<App>, bot: &str, turn: &str) -> String {
    sqlx::query("UPDATE turns SET status='completed_fallback',completed_at=? WHERE id=?")
        .bind(db::now()).bind(turn).execute(&app.db).await.unwrap();
    let conv = db::conversation_id(&app.db, bot).await.unwrap();
    lifecycle::insert_message(app, &conv, Some(turn), "assistant", "screen excerpt", "terminal_fallback", true, None)
        .await.unwrap().id
}

#[tokio::test]
async fn a_muse_stop_beyond_the_log_tail_recovers_any_matching_submit_and_leaves_the_next_turn_in_flight() {
    let env = tt::env().await;
    let app = &env.app;
    let (bot, run, _) = muse_run(app, &env.project_id).await;
    let session = "0123-abcd";
    sqlx::query("UPDATE runs SET native_session_id=? WHERE id=?").bind(session).bind(&run).execute(&app.db).await.unwrap();
    let old = sent_turn(app, &bot, &run, "Please finish task alpha", &muse_at(-6000)).await;
    let submitted = muse_at(-5000);
    assert!(receive_at(app, &bot, submit_for(session, "alpha", "Please finish task alpha"), &submitted, false).await);
    assert!(receive_at(app, &bot, submit_for(session, "alpha", "Please finish task beta"), &submitted, false).await);
    let original_message = fallback(app, &bot, &old).await;
    let next = sent_turn(app, &bot, &run, "Please finish task beta", &muse_at(-2000)).await;

    let dir = app.data_dir.join("test-muse-log");
    let log_dir = dir.join("sessions/2000/01/01").join(session);
    std::fs::create_dir_all(&log_dir).unwrap();
    let log = log_dir.join("session.jsonl");
    let start = json!({"payload_type":"runtime.session","payload":{"kind":"run","run_id":"alpha","event":{"kind":"started","prompt":"Please finish task alpha"}}});
    std::fs::write(&log, format!("{start}\n")).unwrap();
    let mut stop = stop_for(session, "alpha", "Full original alpha reply");
    am_base::muse_hook::enrich(&mut stop, Some(dir.as_path()));
    assert_eq!(stop["agm_user_text"], "Please finish task alpha");
    std::fs::write(&log, format!("{start}\n{}\n", "x".repeat(2 * 1024 * 1024))).unwrap();
    let mut stop = stop_for(session, "alpha", "Full original alpha reply");
    am_base::muse_hook::enrich(&mut stop, Some(dir.as_path()));
    assert!(stop.get("agm_user_text").is_none());

    assert!(receive_at(app, &bot, stop, &muse_at(-4000), true).await);
    assert_eq!(status(app, &old).await, "completed");
    let reply: (String, String, i64) = sqlx::query_as("SELECT content, source, incomplete FROM messages WHERE id=?")
        .bind(&original_message).fetch_one(&app.db).await.unwrap();
    assert_eq!(reply, ("Full original alpha reply".into(), "hook".into(), 0));
    assert_eq!(in_flight(app, &run).await.as_deref(), Some(next.as_str()));
    assert!(texts(app, &next, "assistant").await.is_empty());
    assert!(receive_at(app, &bot, stop_for(session, "beta", "Beta reply"), &muse_at(0), true).await);
    assert_eq!(status(app, &next).await, "completed");
    assert_eq!(texts(app, &next, "assistant").await, ["Beta reply"]);
    assert_eq!(turn_count(app, &run).await, 2);
}

#[tokio::test]
async fn an_unproven_local_muse_stop_cannot_predate_delivery_but_a_remote_clock_is_not_compared() {
    for host in ["local", "example-remote"] {
        let env = tt::env().await;
        let app = &env.app;
        let (bot, run, session) = muse_run(app, &env.project_id).await;
        sqlx::query("UPDATE projects SET host=? WHERE id=?").bind(host).bind(&env.project_id).execute(&app.db).await.unwrap();
        let delivered = muse_at(-2000);
        let next = sent_turn(app, &bot, &run, "Current assignment", &delivered).await;
        assert!(receive_at(app, &bot, stop_for(&session, "old", "Older reply"), &muse_at(-4000), true).await);
        if host == "local" {
            assert_eq!(in_flight(app, &run).await.as_deref(), Some(next.as_str()));
            assert!(texts(app, &next, "assistant").await.is_empty());
            assert!(receive_at(app, &bot, stop_for(&session, "current", "Current reply"), &delivered, true).await);
            assert_eq!(texts(app, &next, "assistant").await, ["Current reply"]);
        } else {
            assert_eq!(texts(app, &next, "assistant").await, ["Older reply"]);
        }
        assert_eq!(status(app, &next).await, "completed");
        assert_eq!(turn_count(app, &run).await, 1);
    }
}

#[tokio::test]
async fn muse_prompt_recovery_does_not_cross_a_bot_or_a_resumed_session() {
    let env = tt::env().await;
    let app = &env.app;
    let (bot, run, session) = muse_run(app, &env.project_id).await;
    let (other, _, _) = muse_run(app, &env.project_id).await;
    let old = sent_turn(app, &bot, &run, "Previous prompt text", &muse_at(-6000)).await;
    fallback(app, &bot, &old).await;
    let resumed = "new-session";
    sqlx::query("UPDATE runs SET native_session_id=NULL,resume_session_id=? WHERE id=?").bind(&session).bind(&run).execute(&app.db).await.unwrap();
    deliver(app, &bot, fixture("session_start.json", resumed)).await;
    let next = sent_turn(app, &bot, &run, "Current prompt text", &muse_at(-2000)).await;
    assert!(receive_at(app, &bot, submit_for(&session, "same-id", "Previous prompt text"), &muse_at(-5000), false).await);
    assert!(receive_at(app, &other, submit_for(resumed, "same-id", "Previous prompt text"), &muse_at(-5000), false).await);
    assert!(receive_at(app, &bot, stop_for(resumed, "same-id", "Unowned reply"), &muse_at(-4000), true).await);
    assert_eq!(status(app, &old).await, "completed_fallback");
    assert_eq!(texts(app, &old, "assistant").await, ["screen excerpt"]);
    assert_eq!(in_flight(app, &run).await.as_deref(), Some(next.as_str()));
    assert!(receive_at(app, &bot, stop_for(resumed, "new-id", "Current reply"), &muse_at(0), true).await);
    assert_eq!(texts(app, &next, "assistant").await, ["Current reply"]);
}

#[tokio::test]
async fn a_changed_muse_stop_revises_its_original_reply_and_identical_stops_are_deduplicated() {
    let env = tt::env().await;
    let app = &env.app;
    let (bot, run, session) = muse_run(app, &env.project_id).await;
    let first = sent_turn(app, &bot, &run, "Original prompt", &muse_at(-6000)).await;
    let short = stop_for(&session, "same-id", "Short");
    let long = stop_for(&session, "same-id", "The final and substantially longer response");
    let stop_at = muse_at(-5000);
    assert!(receive_at(app, &bot, short.clone(), &stop_at, true).await);
    assert!(!receive_at(app, &bot, short.clone(), &muse_at(-4000), true).await);
    let next = sent_turn(app, &bot, &run, "Next prompt", &muse_at(-2000)).await;
    assert!(receive_at(app, &bot, long.clone(), &stop_at, true).await);
    assert!(!receive_at(app, &bot, long, &muse_at(0), true).await);
    assert!(!receive_at(app, &bot, short, &muse_at(0), true).await);
    assert_eq!(texts(app, &first, "assistant").await, ["The final and substantially longer response"]);
    assert_eq!(in_flight(app, &run).await.as_deref(), Some(next.as_str()));
    assert_eq!(turn_count(app, &run).await, 2);
}

#[tokio::test]
async fn a_changed_muse_stop_after_the_notice_is_a_followup_for_its_own_request() {
    use crate::runners::relay_requests::{follow_scan, followup, FollowCfg};

    let env = tt::env().await;
    let app = &env.app;
    let (bot, run, session) = muse_run(app, &env.project_id).await;
    let requester = tt::claude_bot(app, &env.project_id, "muse-requester").await;
    let requester_run = tt::fake_run(app, &requester.id).await;
    sqlx::query("UPDATE runs SET agent_status='working' WHERE id=?").bind(requester_run).execute(&app.db).await.unwrap();
    let turn = sent_turn(app, &bot, &run, "Original prompt", &muse_at(-6000)).await;
    assert!(receive_at(app, &bot, stop_for(&session, "same-id", "Short"), &muse_at(-5000), true).await);
    let request = db::ulid();
    sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at,notified_at) VALUES(?,?,?,'request-key','Original prompt','[]',?,'notified',?,?)")
        .bind(&request).bind(&requester.id).bind(&bot).bind(&turn).bind(muse_at(-6000)).bind(muse_at(-4000)).execute(&app.db).await.unwrap();
    let next = sent_turn(app, &bot, &run, "New request", &muse_at(-3500)).await;
    let correction = stop_for(&session, "same-id", "The final and substantially longer response");
    assert!(receive_at(app, &bot, correction.clone(), &muse_at(-3000), true).await);
    assert!(!receive_at(app, &bot, correction, &muse_at(0), true).await);
    assert_eq!(texts(app, &turn, "assistant").await, ["Short"]);
    let scan = follow_scan(app, &request, &requester.id, &bot, &turn).await.unwrap();
    assert!(scan.ended);
    assert_eq!(scan.own.len(), 1);
    assert_eq!(texts(app, &scan.own[0].id, "assistant").await, ["The final and substantially longer response"]);
    let cfg = FollowCfg { window_sec: 7200, merge_sec: 0 };
    followup(app, &request, &cfg).await.unwrap();
    followup(app, &request, &cfg).await.unwrap();
    let notice: Vec<String> = sqlx::query_scalar("SELECT m.content FROM messages m JOIN turns t ON t.id=m.turn_id WHERE t.client_request_id LIKE ? AND m.role='user'")
        .bind(format!("relay-result:{request}:f:%")).fetch_all(&app.db).await.unwrap();
    assert_eq!(notice.len(), 1);
    assert!(notice[0].contains("後續") && notice[0].contains("The final and substantially longer response"));

    assert!(receive_at(app, &bot, stop_for(&session, "same-id", "Another correction"), &muse_at(0), true).await);
    assert_eq!(in_flight(app, &run).await.as_deref(), Some(next.as_str()));
    let scan = follow_scan(app, &request, &requester.id, &bot, &next).await.unwrap();
    assert!(scan.own.is_empty());
}

#[tokio::test]
async fn a_muse_turn_without_a_stop_still_completes_from_the_screen() {
    let env = tt::env().await;
    let app = &env.app;
    let (bot, run, _) = muse_run(app, &env.project_id).await;
    let turn = sent_turn(app, &bot, &run, "Do the test", &muse_at(-2000)).await;
    env.herdr.set_screen(&format!("pane-{run}"), "❯ Do the test\n\n◆ Screen-only reply.\n\n◆ Worked for 2s\n\n────────\n❯ \n────────\n  muse-ember-1.1 · high\n");
    assert!(crate::lifecycle::poller::test_seams::try_fallback(app, &run, Some(&turn)).await.unwrap());
    assert_eq!(status(app, &turn).await, "completed_fallback");
    assert_eq!(texts(app, &turn, "assistant").await, ["Screen-only reply."]);
}

#[tokio::test]
async fn a_muse_revision_between_reading_and_recording_the_notice_gets_corrected() {
    use crate::runners::relay_requests::{followup, sweep, FollowCfg};

    const FULL: &str = "The complete response with its verification";
    for revise_before_read in [false, true] {
        let env = tt::env().await;
        let app = &env.app;
        let (bot, run, session) = muse_run(app, &env.project_id).await;
        let requester = tt::claude_bot(app, &env.project_id, "muse-requester").await;
        let requester_run = tt::fake_run(app, &requester.id).await;
        sqlx::query("UPDATE runs SET agent_status='working' WHERE id=?")
            .bind(requester_run).execute(&app.db).await.unwrap();
        let turn = sent_turn(app, &bot, &run, "Original prompt", &muse_at(-6000)).await;
        assert!(receive_at(app, &bot, stop_for(&session, "same-id", "Short excerpt"), &muse_at(-5000), true).await);
        let request = db::ulid();
        sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at) VALUES(?,?,?,'request-key','Original prompt','[]',?,'answered',?)")
            .bind(&request).bind(&requester.id).bind(&bot).bind(&turn).bind(muse_at(-6000)).execute(&app.db).await.unwrap();
        let revise = {
            let (app, bot, run, session, turn) = (app.clone(), bot.clone(), run.clone(), session.clone(), turn.clone());
            move || async move {
                assert!(receive_at(&app, &bot, stop_for(&session, "same-id", FULL), &muse_at(-4000), true).await);
                assert_eq!(texts(&app, &turn, "assistant").await, [FULL]);
                assert_eq!(turn_count(&app, &run).await, 1);
            }
        };
        if revise_before_read {
            revise().await;
        } else {
            crate::race_point::arm("prompt_before_bot_lock", &requester.id, revise);
        }
        sweep(app).await;
        let (notice, text): (String, String) = sqlx::query_as(
            "SELECT t.id,m.content FROM turns t JOIN messages m ON m.turn_id=t.id
              WHERE t.client_request_id=? AND m.role='user'",
        ).bind(format!("relay-result:{request}:r0")).fetch_one(&app.db).await.unwrap();
        assert!(text.contains(if revise_before_read { FULL } else { "Short excerpt" }), "{text}");
        sqlx::query("UPDATE turns SET status='in_flight',delivery='ok',delivery_verified=1 WHERE id=?")
            .bind(notice).execute(&app.db).await.unwrap();

        sweep(app).await;
        let cfg = FollowCfg { window_sec: 7200, merge_sec: 0 };
        followup(app, &request, &cfg).await.unwrap();
        let corrections: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM turns WHERE client_request_id GLOB ?")
            .bind(format!("muse-stop-followup:{turn}:*")).fetch_one(&app.db).await.unwrap();
        let results: Vec<String> = sqlx::query_scalar(
            "SELECT m.content FROM messages m JOIN turns t ON t.id=m.turn_id
              WHERE t.client_request_id GLOB ? AND m.role='user'",
        ).bind(format!("relay-result:{request}:f:*")).fetch_all(&app.db).await.unwrap();
        if revise_before_read {
            assert_eq!(corrections, 0);
            assert!(results.is_empty());
        } else {
            assert_eq!(corrections, 1);
            assert_eq!(results.len(), 1);
            assert!(results[0].contains(FULL), "{results:?}");
        }
    }
}

#[tokio::test]
async fn a_muse_spool_stop_cannot_replace_a_newer_reply() {
    const FULL: &str = "The complete response with its verification";
    for notified in [false, true] {
        let env = tt::env().await;
        let app = &env.app;
        let (bot, run, session) = muse_run(app, &env.project_id).await;
        let turn = sent_turn(app, &bot, &run, "Original prompt", &muse_at(-6000)).await;
        if notified {
            assert!(receive_at(app, &bot, stop_for(&session, "same-id", "Initial excerpt"), &muse_at(-5000), true).await);
            let requester = tt::claude_bot(app, &env.project_id, "muse-requester").await;
            sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at,notified_at) VALUES(?,?,?,'request-key','Original prompt','[]',?,'notified',?,?)")
                .bind(db::ulid()).bind(&requester.id).bind(&bot).bind(&turn).bind(muse_at(-6000)).bind(muse_at(-4500))
                .execute(&app.db).await.unwrap();
        }
        assert!(receive_at(app, &bot, stop_for(&session, "same-id", FULL), &muse_at(-3000), true).await);
        assert!(receive_at(app, &bot, stop_for(&session, "same-id", "Obsolete excerpt"), &muse_at(-4000), true).await);

        let corrections: Vec<String> = sqlx::query_scalar(
            "SELECT m.content FROM turns t JOIN messages m ON m.turn_id=t.id
              WHERE t.client_request_id GLOB ? AND m.role='assistant' ORDER BY t.rowid",
        ).bind(format!("muse-stop-followup:{turn}:*")).fetch_all(&app.db).await.unwrap();
        if notified {
            assert_eq!(corrections, [FULL]);
            assert_eq!(texts(app, &turn, "assistant").await, ["Initial excerpt"]);
        } else {
            assert!(corrections.is_empty());
            assert_eq!(texts(app, &turn, "assistant").await, [FULL]);
        }
    }
}

#[tokio::test]
async fn a_mixed_muse_reply_stays_private_across_result_notices() {
    use crate::runners::relay_requests::{followup, sweep, FollowCfg};

    const FIRST: &str = "fake private short reply";
    const FULL: &str = "fake private complete response";
    for timing in ["after_notice", "before_notice_turn", "existing_correction"] {
        let env = tt::env().await;
        let app = &env.app;
        let (bot, run, session) = muse_run(app, &env.project_id).await;
        let requester = tt::claude_bot(app, &env.project_id, "muse-requester").await;
        let requester_run = tt::fake_run(app, &requester.id).await;
        sqlx::query("UPDATE runs SET agent_status='working' WHERE id=?")
            .bind(requester_run).execute(&app.db).await.unwrap();
        let turn = sent_turn(app, &bot, &run, "Original prompt", &muse_at(-6000)).await;
        let conv = db::conversation_id(&app.db, &bot).await.unwrap();
        for (text, via) in [("Original prompt", None), ("fake private supplement", Some("supplement"))] {
            sqlx::query("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,sent_via,created_at)
                VALUES(?,?,?,'user',?,'web',?,?)")
                .bind(db::ulid()).bind(&conv).bind(&turn).bind(text).bind(via).bind(muse_at(-5500))
                .execute(&app.db).await.unwrap();
        }
        assert!(receive_at(app, &bot, stop_for(&session, "same-id", FIRST), &muse_at(-5000), true).await);
        let request = db::ulid();
        sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at)
            VALUES(?,?,?,'mixed-key','Original prompt','[]',?,'answered',?)")
            .bind(&request).bind(&requester.id).bind(&bot).bind(&turn).bind(muse_at(-6000)).execute(&app.db).await.unwrap();

        if timing == "before_notice_turn" {
            let (app, bot, session) = (app.clone(), bot.clone(), session.clone());
            crate::race_point::arm("prompt_before_bot_lock", &requester.id, move || async move {
                assert!(receive_at(&app, &bot, stop_for(&session, "same-id", FULL), &muse_at(-4000), true).await);
            });
        }
        sweep(app).await;
        let (notice, text): (String, String) = sqlx::query_as(
            "SELECT t.id,m.content FROM turns t JOIN messages m ON m.turn_id=t.id
              WHERE t.client_request_id=? AND m.role='user'",
        ).bind(format!("relay-result:{request}:r0")).fetch_one(&app.db).await.unwrap();
        assert!(text.contains("無法可靠歸屬回覆") && !text.contains("fake private"), "{timing}: {text}");
        sqlx::query("UPDATE turns SET status='in_flight',delivery='ok',delivery_verified=1 WHERE id=?")
            .bind(notice).execute(&app.db).await.unwrap();
        sweep(app).await;
        let state: String = sqlx::query_scalar("SELECT state FROM relay_requests WHERE id=?")
            .bind(&request).fetch_one(&app.db).await.unwrap();
        assert_eq!(state, "notified");

        let expected_corrections: i64 = if timing == "existing_correction" {
            let legacy = db::ulid();
            sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,created_at,completed_at)
                 VALUES(?,?,?,'external','completed','ok',?,?,?)")
                .bind(&legacy).bind(&conv).bind(&run).bind(format!("muse-stop-followup:{turn}:{legacy}"))
                .bind(db::now()).bind(db::now()).execute(&app.db).await.unwrap();
            sqlx::query("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at)
                 VALUES(?,?,?,'assistant',?,'hook',?)")
                .bind(db::ulid()).bind(&conv).bind(&legacy).bind(FULL).bind(db::now()).execute(&app.db).await.unwrap();
            1
        } else {
            if timing == "after_notice" {
                assert!(receive_at(app, &bot, stop_for(&session, "same-id", FULL), &muse_at(-4000), true).await);
            }
            assert_eq!(texts(app, &turn, "assistant").await, [FULL], "{timing}");
            0
        };
        followup(app, &request, &FollowCfg { window_sec: 7200, merge_sec: 0 }).await.unwrap();
        let corrections: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM turns WHERE client_request_id GLOB ?")
            .bind(format!("muse-stop-followup:{turn}:*")).fetch_one(&app.db).await.unwrap();
        assert_eq!(corrections, expected_corrections, "{timing}");
        let notices: Vec<String> = sqlx::query_scalar(
            "SELECT m.content FROM messages m JOIN turns t ON t.id=m.turn_id
             WHERE t.client_request_id GLOB ? AND m.role='user'",
        ).bind(format!("relay-result:{request}:*")).fetch_all(&app.db).await.unwrap();
        assert!(notices.iter().all(|notice| !notice.contains("fake private")), "{timing}: {notices:?}");
    }
}
