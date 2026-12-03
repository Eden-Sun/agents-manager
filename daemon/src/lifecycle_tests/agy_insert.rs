//! #2266：agy 回合等背景工作時，使用者排著的訊息插進同一回合；回覆、歸屬、重啟與過期證據。
use crate::lifecycle_tests::prelude::*;
use std::sync::Arc;
use crate::hookrecv::{process, process_for, HookBody};
use crate::lifecycle::agy_busy;
use crate::lifecycle::busy_send::test_seams::queue_awaiting_idle;
use crate::lifecycle::queue::flush_queued_locked;
use crate::lifecycle::race_point;
use crate::lifecycle::{poller, prompt, stuck_turns};
use crate::testing::{self as tt, LivePane};

const FOOTER: &str = "  ● [04:08:02] sleep 150; echo BG-END running\n────────────────────────────────────────\n? for shortcuts        Gemini 4 Neon · high · 1 task(s) · /tasks";
const SID: &str = "5b1c9a30-2266-4a00-8000-00000000a001";

struct F {
    env: tt::Env,
    bot: String,
    run: String,
    pane: String,
    conv: String,
    turn: String,
}

fn waiting_pane() -> LivePane {
    LivePane { agy: true, no_spinner: true, width: Some(120), notice: Some(FOOTER.into()), ..Default::default() }
}

async fn fixture() -> F {
    let env = tt::env().await;
    let bot = tt::claude_bot(&env.app, &env.project_id, "agy-insert").await.id;
    sqlx::query("UPDATE bots SET kind='agy' WHERE id=?").bind(&bot).execute(&env.app.db).await.unwrap();
    let run = tt::fake_run(&env.app, &bot).await;
    sqlx::query("UPDATE runs SET native_session_id=? WHERE id=?").bind(SID).bind(&run).execute(&env.app.db).await.unwrap();
    let conv = db::conversation_id(&env.app.db, &bot).await.unwrap();
    let pane = format!("pane-{bot}");
    env.herdr.live_pane(&pane, waiting_pane());
    let turn = in_flight(&env.app, &conv, &run, "first prompt", 60).await;
    let f = F { env, bot, run, pane, conv, turn };
    f.statusline("idle", 1, json!({})).await;
    f
}

async fn in_flight(app: &Arc<App>, conv: &str, run: &str, text: &str, secs_ago: i64) -> String {
    let id = db::ulid();
    let at = db::iso_in(-secs_ago);
    sqlx::query("INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,delivery_verified,prompt_text,created_at,delivered_at) VALUES (?,?,?,'web','in_flight','ok',1,?,?,?)")
        .bind(&id).bind(conv).bind(run).bind(text).bind(&at).bind(&at).execute(&app.db).await.unwrap();
    sqlx::query("INSERT INTO messages (id,conversation_id,turn_id,role,content,source,created_at) VALUES (?,?,?,'user',?,'web',?)")
        .bind(db::ulid()).bind(conv).bind(&id).bind(text).bind(&at).execute(&app.db).await.unwrap();
    id
}

impl F {
    fn app(&self) -> &Arc<App> {
        &self.env.app
    }

    async fn hook(&self, payload: Value, at: Option<String>) {
        let body = HookBody { bot_id: self.bot.clone(), provider: "agy".into(), payload, received_at: at, truncated: false, run_id: Some(self.run.clone()) };
        process(self.app(), &body).await.unwrap();
    }

    async fn statusline(&self, state: &str, tasks: u32, extra: Value) {
        let mut p = json!({"hookEventName": "state", "conversation_id": SID, "agent_state": state, "task_count": tasks});
        for (k, v) in extra.as_object().unwrap() {
            p[k] = v.clone();
        }
        self.hook(p, None).await;
    }

    fn stop_payload(idle: bool, input: &str, reply: &str) -> Value {
        json!({"hookEventName": "Stop", "conversationId": SID, "terminationReason": "NO_TOOL_CALL", "fullyIdle": idle, "lastUserInput": input, "lastAssistantMessage": reply})
    }

    async fn stop(&self, idle: bool, input: &str, reply: &str) {
        self.hook(Self::stop_payload(idle, input, reply), None).await;
    }

    async fn send(&self, text: &str, key: &str) -> String {
        queue_awaiting_idle(self.app(), &self.conv, &self.bot, text, text, key, prompt::RelaySrc::user(None), &[]).await.unwrap().turn_id
    }

    async fn flush(&self) {
        let lock = self.app().bot_lock(&self.bot).await;
        let _g = lock.lock().await;
        flush_queued_locked(self.app(), &self.bot).await.unwrap();
    }

    fn typed(&self, text: &str) -> usize {
        self.env.herdr.pane(&self.pane).unwrap().transcript.iter().filter(|l| l.trim_start_matches(['❯', '>', ' ']) == text).count()
    }

    async fn status(&self, turn: &str) -> Option<String> {
        sqlx::query_scalar("SELECT status FROM turns WHERE id=?").bind(turn).fetch_optional(&self.app().db).await.unwrap()
    }

    async fn messages(&self, turn: &str) -> Vec<(String, String, Option<String>)> {
        sqlx::query_as("SELECT role,content,sent_via FROM messages WHERE turn_id=? ORDER BY created_at,rowid").bind(turn).fetch_all(&self.app().db).await.unwrap()
    }

    async fn replies(&self, turn: &str) -> Vec<String> {
        self.messages(turn).await.into_iter().filter(|(r, ..)| r == "assistant").map(|(_, c, _)| c).collect()
    }

    async fn run_row(&self) -> db::Run {
        db::run(&self.app().db, &self.run).await.unwrap().unwrap()
    }
}

#[tokio::test]
async fn a_users_message_goes_into_the_waiting_turn_and_every_reply_stays_there() {
    let f = fixture().await;
    f.stop(false, "first prompt", "TIMER-SET").await;
    assert_eq!(f.status(&f.turn).await.as_deref(), Some("in_flight"));
    assert_eq!(f.replies(&f.turn).await, ["TIMER-SET"]);
    let queued = f.send("Cancel the timer", "k1").await;
    f.flush().await;

    assert_eq!(f.typed("Cancel the timer"), 1, "{:?}", f.env.herdr.methods());
    let delivery: String = sqlx::query_scalar("SELECT delivery FROM codex_steers WHERE bot_id=? AND client_request_id='k1'").bind(&f.bot).fetch_one(&f.app().db).await.unwrap();
    assert_eq!(delivery, "ok");
    assert_eq!(f.status(&queued).await, None, "不另開回合");
    assert_eq!(f.status(&f.turn).await.as_deref(), Some("in_flight"), "原回合不因插話收尾");
    let prompt_text: String = sqlx::query_scalar("SELECT prompt_text FROM turns WHERE id=?").bind(&f.turn).fetch_one(&f.app().db).await.unwrap();
    assert_eq!(prompt_text, "first prompt");
    assert!(f.messages(&f.turn).await.contains(&("user".into(), "Cancel the timer".into(), Some("supplement".into()))));

    f.stop(false, "Cancel the timer", "MID").await;
    f.stop(true, "Cancel the timer", "FINAL").await;
    assert_eq!(f.status(&f.turn).await.as_deref(), Some("completed"));
    assert_eq!(f.replies(&f.turn).await, ["TIMER-SET", "MID", "FINAL"]);
}

#[tokio::test]
async fn a_single_timer_turn_ends_once_even_when_the_last_stop_repeats_the_reply() {
    let f = fixture().await;
    f.stop(false, "first prompt", "TIMER-SET").await;
    f.stop(false, "first prompt", "TIMER-FIRED").await;
    f.stop(true, "first prompt", "TIMER-FIRED").await;
    assert_eq!(f.status(&f.turn).await.as_deref(), Some("completed"));
    assert_eq!(f.replies(&f.turn).await, ["TIMER-SET", "TIMER-FIRED"]);
}

#[tokio::test]
async fn a_replayed_inbox_event_does_not_add_the_mid_reply_twice() {
    let f = fixture().await;
    let body = HookBody { bot_id: f.bot.clone(), provider: "agy".into(), payload: F::stop_payload(false, "first prompt", "MID"), received_at: None, truncated: false, run_id: Some(f.run.clone()) };
    process_for(f.app(), &body, Some("event-1")).await.unwrap();
    f.stop(false, "first prompt", "NEXT").await;
    process_for(f.app(), &body, Some("event-1")).await.unwrap();
    assert_eq!(f.replies(&f.turn).await, ["MID", "NEXT"]);
}

#[tokio::test]
async fn a_cron_keeps_the_turn_open_until_the_user_cancels_it() {
    let f = fixture().await;
    f.stop(false, "first prompt", "CRON-SET").await;
    f.stop(false, "first prompt", "TICK 1").await;
    f.stop(false, "first prompt", "TICK 2").await;
    f.send("Cancel the cron job", "k1").await;
    f.flush().await;
    f.stop(true, "Cancel the cron job", "CRON-GONE").await;
    assert_eq!(f.status(&f.turn).await.as_deref(), Some("completed"));
    assert_eq!(f.replies(&f.turn).await, ["CRON-SET", "TICK 1", "TICK 2", "CRON-GONE"]);
}

#[tokio::test]
async fn bots_daemon_notices_and_schedules_keep_waiting_for_full_idle() {
    let f = fixture().await;
    for (src, key) in [(prompt::RelaySrc::trusted(Some("daemon")), "relay"), (prompt::RelaySrc::daemon_notice(Some("daemon")), "notice"), (prompt::RelaySrc::user(Some("daemon")), "as-user")] {
        let id = queue_awaiting_idle(f.app(), &f.conv, &f.bot, key, key, key, src, &[]).await.unwrap().turn_id;
        f.flush().await;
        assert_eq!(f.status(&id).await.as_deref(), Some("queued"), "{key}");
        assert_eq!(f.typed(key), 0);
        sqlx::query("UPDATE turns SET status='failed' WHERE id=?").bind(&id).execute(&f.app().db).await.unwrap();
    }
}

#[tokio::test]
async fn nothing_is_typed_unless_agy_is_idle_at_an_empty_prompt() {
    let rule = "────────────────────────────────────────";
    let screens = [
        ("草稿", format!("{rule}\n> half written\n{rule}\n{FOOTER}\n")),
        ("spinner", format!("⣾ Working... (3s)\n\n{rule}\n>\n{rule}\nesc to cancel    Gemini 4 Neon · high · 1 task(s) · /tasks\n")),
        ("前景指令", format!("○ Running (cargo test · 12s)\n{rule}\n>\n{rule}\n{FOOTER}\n")),
        ("權限框", "\n ⚡ Run this command?\n\n   git status\n   Reason: check the tree\n\n > Allow once\n   Deny\n".to_string()),
    ];
    for (why, screen) in screens {
        let f = fixture().await;
        let queued = f.send("hello", "k1").await;
        f.env.herdr.drop_live_pane(&f.pane);
        f.env.herdr.set_screen(&f.pane, &screen);
        f.flush().await;
        assert_eq!(f.status(&queued).await.as_deref(), Some("queued"), "{why}");
        assert!(!f.env.herdr.methods().iter().any(|m| m == "agent.prompt" || m == "pane.send_text" || m == "pane.send_keys"), "{why}");
        let tries: i64 = sqlx::query_scalar("SELECT flush_retries FROM turns WHERE id=?").bind(&queued).fetch_one(&f.app().db).await.unwrap();
        assert_eq!(tries, 0, "{why}：等條件不花送達重試");
    }
    for (why, state, tasks, extra) in [("待確認", "idle", 1, json!({"tool_confirmation_pending": true})), ("思考中", "thinking", 1, json!({}))] {
        let f = fixture().await;
        let queued = f.send("hello", "k1").await;
        f.statusline(state, tasks, extra).await;
        f.flush().await;
        assert_eq!(f.status(&queued).await.as_deref(), Some("queued"), "{why}");
        assert_eq!(f.typed("hello"), 0, "{why}");
    }
}

#[tokio::test]
async fn an_unreadable_pane_or_an_unproven_first_prompt_keeps_the_message_queued() {
    let f = fixture().await;
    let queued = f.send("hello", "k1").await;
    f.env.herdr.fail_next("pane.read", tt::Fault::Refuse);
    f.flush().await;
    assert_eq!(f.status(&queued).await.as_deref(), Some("queued"));
    sqlx::query("UPDATE turns SET delivery='unknown' WHERE id=?").bind(&f.turn).execute(&f.app().db).await.unwrap();
    f.flush().await;
    assert_eq!(f.status(&queued).await.as_deref(), Some("queued"));
    assert_eq!(f.typed("hello"), 0);
}

#[tokio::test]
async fn an_old_report_is_not_enough_unless_the_terminal_still_shows_the_job() {
    let f = fixture().await;
    let old = db::iso_in(-(agy_busy::STALE_AFTER_SECS + 5));
    sqlx::query("UPDATE runs SET status_json=NULL WHERE id=?").bind(&f.run).execute(&f.app().db).await.unwrap();
    agy_busy::forget_for_test(&f.run);
    f.hook(json!({"hookEventName": "state", "conversation_id": SID, "agent_state": "idle", "task_count": 1}), Some(old)).await;
    f.env.herdr.live_pane(&f.pane, LivePane { notice: None, ..waiting_pane() });
    let queued = f.send("hello", "k1").await;
    f.flush().await;
    assert_eq!(f.status(&queued).await.as_deref(), Some("queued"));
    f.env.herdr.live_pane(&f.pane, waiting_pane());
    f.flush().await;
    assert_eq!(f.typed("hello"), 1);
}

#[tokio::test]
async fn each_message_waits_for_a_fresh_idle_report_and_three_equal_texts_stay_in_order() {
    let f = fixture().await;
    for n in 1..=3 {
        f.send("繼續", &format!("k{n}")).await;
        f.flush().await;
        assert_eq!(f.typed("繼續"), n, "第 {n} 則");
        if n < 3 {
            let next = f.send("繼續", &format!("probe{n}")).await;
            f.flush().await;
            assert_eq!(f.typed("繼續"), n, "還沒有新的閒置回報，不送下一則");
            sqlx::query("DELETE FROM messages WHERE turn_id=?").bind(&next).execute(&f.app().db).await.unwrap();
            sqlx::query("DELETE FROM turns WHERE id=?").bind(&next).execute(&f.app().db).await.unwrap();
        }
        tokio::time::sleep(std::time::Duration::from_millis(5)).await;
        f.stop(false, "繼續", &format!("R{n}")).await;
        f.statusline("idle", 1, json!({})).await;
    }
    let shown: Vec<String> = f.messages(&f.turn).await.into_iter().map(|(_, c, _)| c).collect();
    assert_eq!(shown, ["first prompt", "繼續", "R1", "繼續", "R2", "繼續", "R3"]);
    let supplements: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM messages WHERE turn_id=? AND sent_via='supplement'").bind(&f.turn).fetch_one(&f.app().db).await.unwrap();
    assert_eq!(supplements, 3);
}

#[tokio::test]
async fn a_resend_of_the_same_request_returns_the_turn_it_went_into() {
    let f = fixture().await;
    f.send("hello", "k1").await;
    f.flush().await;
    let again = prompt::prompt(f.app(), &f.bot, "hello", "k1").await.unwrap();
    assert_eq!(again.turn_id, f.turn);
    assert_eq!(f.typed("hello"), 1);
    assert!(matches!(prompt::prompt(f.app(), &f.bot, "other", "k1").await, Err(LcError::Conflict(_))));
}

#[tokio::test]
async fn an_unproven_insert_is_never_retyped_and_the_hook_can_still_confirm_it() {
    let f = fixture().await;
    let queued = f.send("hello", "k1").await;
    f.env.herdr.fail_next("pane.send_keys", tt::Fault::DropAfter);
    f.env.herdr.live_pane(&f.pane, LivePane { hide_echo: true, ..waiting_pane() });
    f.flush().await;
    let delivery: String = sqlx::query_scalar("SELECT delivery FROM codex_steers WHERE bot_id=? AND client_request_id='k1'").bind(&f.bot).fetch_one(&f.app().db).await.unwrap();
    assert_eq!(delivery, "unknown");
    assert_eq!(f.status(&queued).await, None);
    assert!(f.messages(&f.turn).await.iter().any(|(r, c, _)| r == "system" && c.contains("不會自動重送")));
    let sent = f.env.herdr.calls_to("pane.send_text").len();
    f.flush().await;
    assert_eq!(f.env.herdr.calls_to("pane.send_text").len(), sent);
    let pre = json!({"hookEventName": "PreInvocation", "conversationId": SID, "lastUserInput": "hello"});
    f.hook(pre.clone(), None).await;
    f.hook(pre, None).await;
    let notes = f.messages(&f.turn).await.into_iter().filter(|(r, c, _)| r == "system" && c.contains("確認送達")).count();
    assert_eq!(notes, 1);
}

#[tokio::test]
async fn a_daemon_that_died_between_typing_and_recording_only_records() {
    let f = fixture().await;
    let queued = f.send("hello", "k1").await;
    sqlx::query("INSERT INTO codex_steers (bot_id,client_request_id,turn_id,text_hash,delivery,created_at) VALUES (?,'k1',?,'h','pending',?)")
        .bind(&f.bot).bind(&f.turn).bind(db::now()).execute(&f.app().db).await.unwrap();
    f.flush().await;
    assert_eq!(f.status(&queued).await, None);
    assert!(!f.env.herdr.methods().iter().any(|m| m == "pane.send_text"), "不重打");
    assert!(f.messages(&f.turn).await.contains(&("user".into(), "hello".into(), Some("supplement".into()))));
}

#[tokio::test]
async fn a_turn_that_changes_while_the_screen_is_read_is_not_typed_into() {
    let f = fixture().await;
    let queued = f.send("hello", "k1").await;
    let (db2, turn) = (f.app().db.clone(), f.turn.clone());
    race_point::arm("agy_insert_after_screen", &f.bot, move || async move {
        sqlx::query("UPDATE turns SET status='completed' WHERE id=?").bind(turn).execute(&db2).await.unwrap();
    });
    f.flush().await;
    assert_eq!(f.status(&queued).await.as_deref(), Some("queued"));
    assert_eq!(f.typed("hello"), 0);
}

#[tokio::test]
async fn an_expected_result_is_returned_once_with_every_reply_after_an_insert() {
    let f = fixture().await;
    let app = f.app();
    let from = tt::claude_bot(app, &f.env.project_id, "asker").await;
    let frun = tt::fake_run(app, &from.id).await;
    sqlx::query("UPDATE runs SET agent_status='working' WHERE id=?").bind(&frun).execute(&app.db).await.unwrap();
    let id = db::ulid();
    sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at) VALUES(?,?,?,'key','first prompt','[]',?,'delivered',?)")
        .bind(&id).bind(&from.id).bind(&f.bot).bind(&f.turn).bind(db::now()).execute(&app.db).await.unwrap();
    let fconv = db::conversation_id(&app.db, &from.id).await.unwrap();
    let notices = || async {
        sqlx::query_scalar::<_, String>("SELECT m.content FROM messages m JOIN turns t ON t.id=m.turn_id WHERE t.conversation_id=? AND t.queue_class='daemon' AND m.role='user'")
            .bind(&fconv).fetch_all(&app.db).await.unwrap()
    };
    f.stop(false, "first prompt", "RESULT: benchmark = 42. Timer left running.").await;
    f.send("thanks, cancel the timer", "k1").await;
    f.flush().await;
    crate::runners::relay_requests::sweep(app).await;
    assert!(notices().await.is_empty(), "還沒完全閒置，不提早結案");
    f.stop(true, "thanks, cancel the timer", "Timer cancelled.").await;
    crate::runners::relay_requests::sweep(app).await;
    crate::runners::relay_requests::sweep(app).await;
    let got = notices().await;
    assert_eq!(got.len(), 1, "{got:?}");
    let at = |s: &str| got[0].find(s).unwrap_or_else(|| panic!("{s}: {}", got[0]));
    assert!(at("中間有使用者補充") < at("RESULT: benchmark = 42") && at("RESULT: benchmark = 42") < at("Timer cancelled."), "{}", got[0]);
    assert!(!got[0].contains("混入其他輸入"));
    assert_eq!(f.typed("thanks, cancel the timer"), 1);
}

#[tokio::test]
async fn a_late_stop_belongs_to_the_turn_it_answers_not_to_the_next_one() {
    let f = fixture().await;
    sqlx::query("UPDATE turns SET status='completed_fallback', completed_at=? WHERE id=?").bind(db::iso_in(-1800)).bind(&f.turn).execute(&f.app().db).await.unwrap();
    let next = in_flight(f.app(), &f.conv, &f.run, "second prompt", 5).await;
    agy_busy::mark_not_idle(&f.run, &next);
    f.stop(false, "first prompt", "LATE MID").await;
    f.stop(true, "first prompt", "LATE FINAL").await;
    assert_eq!(f.status(&f.turn).await.as_deref(), Some("completed"));
    assert_eq!(f.replies(&f.turn).await, ["LATE MID", "LATE FINAL"]);
    assert_eq!(f.status(&next).await.as_deref(), Some("in_flight"));
    assert!(f.replies(&next).await.is_empty());
    assert!(agy_busy::holds(&f.run, &next), "舊回合的 Stop 不解除新回合的忙碌證據");
    f.stop(true, "second prompt", "SECOND").await;
    assert_eq!(f.replies(&next).await, ["SECOND"]);
}

#[tokio::test]
async fn equal_prompts_are_told_apart_by_when_the_stop_fired() {
    let f = fixture().await;
    sqlx::query("UPDATE turns SET status='completed_fallback', completed_at=? WHERE id=?").bind(db::iso_in(-20)).bind(&f.turn).execute(&f.app().db).await.unwrap();
    let next = in_flight(f.app(), &f.conv, &f.run, "first prompt", 5).await;
    f.hook(F::stop_payload(true, "first prompt", "OLD"), Some(db::iso_in(-15))).await;
    assert_eq!(f.status(&next).await.as_deref(), Some("in_flight"));
    assert_eq!(f.replies(&f.turn).await, ["OLD"]);
    f.hook(F::stop_payload(true, "first prompt", "NEW"), Some(db::now())).await;
    assert_eq!(f.status(&next).await.as_deref(), Some("completed"));
    assert_eq!(f.replies(&next).await, ["NEW"]);
}

async fn idle_sweep(f: &F, minutes: u64) -> Vec<String> {
    let t0 = std::time::Instant::now();
    stuck_turns::observe_at(&f.run, "idle", t0);
    let later = t0 + std::time::Duration::from_secs(minutes * 60);
    stuck_turns::sweep_at(f.app(), None, later, std::time::Duration::from_secs(300)).await
}

#[tokio::test]
async fn after_a_restart_known_background_work_keeps_the_turn_at_5_and_59_minutes() {
    for footer in [Some(FOOTER.to_string()), None] {
        for minutes in [5, 59] {
            let f = fixture().await;
            agy_busy::forget_for_test(&f.run);
            if footer.is_some() {
                sqlx::query("UPDATE runs SET status_json=NULL WHERE id=?").bind(&f.run).execute(&f.app().db).await.unwrap();
            }
            f.env.herdr.live_pane(&f.pane, LivePane { notice: footer.clone(), ..waiting_pane() });
            assert_eq!(idle_sweep(&f, minutes).await, Vec::<String>::new(), "{minutes} 分、畫面標著={}", footer.is_some());
            assert!(!poller::test_seams::try_fallback(f.app(), &f.run, Some(&f.turn)).await.unwrap());
            assert_eq!(f.status(&f.turn).await.as_deref(), Some("in_flight"));
        }
    }
}

#[tokio::test]
async fn an_unreadable_screen_is_not_an_empty_one() {
    let f = fixture().await;
    f.statusline("idle", 0, json!({})).await;
    f.env.herdr.fail_next("pane.read", tt::Fault::Refuse);
    assert_eq!(idle_sweep(&f, 30).await, Vec::<String>::new());
    assert_eq!(f.status(&f.turn).await.as_deref(), Some("in_flight"));
}

#[tokio::test]
async fn stale_evidence_is_dropped_only_when_the_screen_has_also_stood_still() {
    let f = fixture().await;
    let run = f.run_row().await;
    let at = |secs: i64| chrono::Utc::now() + chrono::Duration::seconds(secs);
    let rest = LivePane { notice: None, ..waiting_pane() }.render();
    let busy = waiting_pane().render();
    let hold = |secs| crate::lifecycle::agy_wait::release_if_stale_at(f.app(), &run, &rest, at(secs));
    assert!(!hold(0).await);
    assert!(!hold(3500).await, "報過背景工作的要滿一小時");
    assert!(!crate::lifecycle::agy_wait::release_if_stale_at(f.app(), &run, &busy, at(3700)).await, "畫面還標著背景工作");
    assert!(!hold(3710).await, "畫面剛變過，重新算");
    assert!(agy_busy::holds(&f.run, &f.turn));
    assert!(hold(3710 + 3610).await);
    assert!(!agy_busy::holds(&f.run, &f.turn));
}

#[tokio::test]
async fn a_not_idle_stop_without_any_count_also_waits_an_hour() {
    let f = fixture().await;
    f.statusline("idle", 0, json!({})).await;
    f.stop(false, "first prompt", "WAITING").await;
    let run = f.run_row().await;
    let rest = LivePane { notice: None, ..waiting_pane() }.render();
    let hold = |secs: i64| crate::lifecycle::agy_wait::release_if_stale_at(f.app(), &run, &rest, chrono::Utc::now() + chrono::Duration::seconds(secs));
    assert!(!hold(0).await);
    assert!(!hold(610).await);
    assert!(!hold(3590).await);
    assert!(agy_busy::holds(&f.run, &f.turn));
    assert!(hold(3610).await);
    assert!(!agy_busy::holds(&f.run, &f.turn));
}

#[tokio::test]
async fn a_finished_turns_last_statusline_does_not_hold_the_queue_after_a_restart() {
    for released_by_age in [false, true] {
        let f = fixture().await;
        if released_by_age {
            let run = f.run_row().await;
            let rest = LivePane { notice: None, ..waiting_pane() }.render();
            for secs in [0, 3610] {
                let now = chrono::Utc::now() + chrono::Duration::seconds(secs);
                assert_eq!(crate::lifecycle::agy_wait::release_if_stale_at(f.app(), &run, &rest, now).await, secs > 0);
            }
            sqlx::query("UPDATE turns SET status='completed_fallback',completed_at=? WHERE id=?").bind(db::now()).bind(&f.turn).execute(&f.app().db).await.unwrap();
        } else {
            f.stop(true, "first prompt", "DONE").await;
            assert_eq!(f.status(&f.turn).await.as_deref(), Some("completed"));
        }
        agy_busy::forget_for_test(&f.run);
        f.env.herdr.live_pane(&f.pane, LivePane { notice: None, ..waiting_pane() });
        f.send("next job", "k1").await;
        f.flush().await;
        assert_eq!(f.typed("next job"), 1, "released_by_age={released_by_age}");
    }
}

#[tokio::test]
async fn a_late_remote_statusline_does_not_override_a_newer_one() {
    let f = fixture().await;
    f.hook(json!({"hookEventName": "state", "conversation_id": SID, "agent_state": "idle", "task_count": 0}), Some(db::iso_in(-30))).await;
    assert!(agy_busy::holds(&f.run, &f.turn), "晚到的舊狀態不解鎖");
    assert_eq!(agy_busy::live_state(&f.run).unwrap().task_count, 1);
}

#[tokio::test]
async fn the_api_run_says_what_agy_is_waiting_for() {
    let f = fixture().await;
    let project = |run: db::Run| crate::background_jobs::run_json(f.app(), &Some(run), Some(&f.run))["agy_waiting"].clone();
    let shown = project(f.run_row().await);
    assert_eq!((shown["tasks"].as_u64(), shown["on_screen"].as_bool()), (Some(1), Some(false)));
    assert!(shown["reported_at"].is_string());
    agy_busy::forget_for_test(&f.run);
    assert_eq!(project(f.run_row().await)["tasks"], 1, "重啟後從存下來的 statusLine 接回");
    f.statusline("working", 1, json!({})).await;
    assert!(project(f.run_row().await).is_null());
    f.statusline("idle", 0, json!({})).await;
    assert!(project(f.run_row().await).is_null());
}

#[tokio::test]
async fn idle_sleep_waits_when_the_background_count_cannot_be_read() {
    let f = fixture().await;
    sqlx::query("UPDATE turns SET status='completed' WHERE id=?").bind(&f.turn).execute(&f.app().db).await.unwrap();
    f.env.herdr.know_pane(&f.pane);
    f.env.herdr.fail_next("pane.read", tt::Fault::Refuse);
    let lock = f.app().bot_lock(&f.bot).await;
    let _g = lock.lock().await;
    let busy = |r: LcResult<bool>| match r {
        Err(LcError::Conflict(v)) => v["busy"].as_str().unwrap_or("").to_string(),
        other => panic!("{other:?}"),
    };
    assert_eq!(busy(crate::lifecycle::stop::stop_bot_locked_if_idle(f.app(), &f.bot).await), "background_jobs_unreadable");
    assert_eq!(busy(crate::lifecycle::stop::stop_bot_locked_if_idle(f.app(), &f.bot).await), "background_jobs");
    assert_eq!(f.run_row().await.state, "running");
}
