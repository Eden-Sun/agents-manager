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

fn write_transcript(sid: &str, secs_ago: u64) {
    let file = crate::agy_support::transcript_path(&crate::home::dir().unwrap(), sid);
    std::fs::create_dir_all(file.parent().unwrap()).unwrap();
    std::fs::write(&file, "{}\n").unwrap();
    std::fs::File::options().write(true).open(&file).unwrap().set_modified(std::time::SystemTime::now() - std::time::Duration::from_secs(secs_ago)).unwrap();
}

async fn fixture() -> F {
    static TRANSCRIPT: std::sync::Once = std::sync::Once::new();
    TRANSCRIPT.call_once(|| write_transcript(SID, 86_400));
    let env = tt::env().await;
    let bot = tt::claude_bot(&env.app, &env.project_id, "agy-insert").await.id;
    sqlx::query("UPDATE bots SET kind='agy' WHERE id=?").bind(&bot).execute(&env.app.db).await.unwrap();
    let run = tt::fake_run(&env.app, &bot).await;
    sqlx::query("UPDATE runs SET native_session_id=? WHERE id=?").bind(SID).bind(&run).execute(&env.app.db).await.unwrap();
    let conv = db::conversation_id(&env.app.db, &bot).await.unwrap();
    let pane = format!("pane-{bot}");
    env.herdr.live_pane(&pane, waiting_pane());
    env.herdr.set_agent(&format!("agy-{bot}"), &pane, false);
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
    for (why, state, tasks, extra) in [("待確認", "idle", 1, json!({"tool_confirmation_pending": true})), ("還有沒處理的輸入", "idle", 1, json!({"pending_input_count": 2})), ("思考中", "thinking", 1, json!({}))] {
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

/// 最後一筆閒置回報是半小時前：計時器一直掛著，agy 沒有狀態變化就不會再報。
async fn idle_for_half_an_hour() -> F {
    let f = fixture().await;
    sqlx::query("UPDATE runs SET status_json=NULL WHERE id=?").bind(&f.run).execute(&f.app().db).await.unwrap();
    agy_busy::forget_for_test(&f.run);
    f.hook(json!({"hookEventName": "state", "conversation_id": SID, "agent_state": "idle", "task_count": 1}), Some(db::iso_in(-1800))).await;
    f
}

#[tokio::test]
async fn a_message_goes_in_after_half_an_hour_of_waiting_on_a_timer() {
    let f = idle_for_half_an_hour().await;
    f.stop(false, "first prompt", "TIMER-SET").await;
    f.send("Cancel the timer", "k1").await;
    f.flush().await;
    assert_eq!(f.typed("Cancel the timer"), 1, "{:?}", crate::lifecycle::agy_insert::held(&f.run));
    assert_eq!(f.status(&f.turn).await.as_deref(), Some("in_flight"));
}

async fn inbox_event(f: &F, event: &str, conversation: &str, secs_ago: i64, processed: bool) {
    let body = HookBody { bot_id: f.bot.clone(), provider: "agy".into(), payload: json!({"hookEventName": event, "conversationId": conversation}), received_at: Some(db::iso_in(-secs_ago)), truncated: false, run_id: Some(f.run.clone()) };
    crate::hook_inbox::accept(&f.app().db, &body, crate::hook_inbox::Source::Http).await.unwrap();
    if processed {
        sqlx::query("UPDATE hook_events SET processed_at=? WHERE bot_id=?").bind(db::now()).bind(&f.bot).execute(&f.app().db).await.unwrap();
    }
}

#[tokio::test]
async fn anything_after_the_last_idle_report_that_says_otherwise_keeps_the_message_queued() {
    for (why, held) in [
        ("transcript grew", "working"),
        ("no transcript", "transcript_unreadable"),
        ("spool", "hooks_unavailable"),
        ("pending hook", "checking"),
        ("newer hook", "working"),
        ("spinner", "working"),
        ("draft", "terminal_input"),
    ] {
        let f = idle_for_half_an_hour().await;
        let app = f.app();
        match why {
            "transcript grew" | "no transcript" => {
                let sid = format!("c-{}", db::ulid());
                if why == "transcript grew" {
                    write_transcript(&sid, 1700);
                }
                sqlx::query("UPDATE runs SET native_session_id=? WHERE id=?").bind(&sid).bind(&f.run).execute(&app.db).await.unwrap();
            }
            "spool" => std::fs::create_dir_all(crate::hookrecv::HookHost::hook_bot_dir(app, &f.bot).unwrap().join("hook-spool.jsonl.replaying")).unwrap(),
            "pending hook" => inbox_event(&f, "PostToolUse", SID, 1700, false).await,
            "newer hook" => inbox_event(&f, "PreInvocation", SID, 1700, true).await,
            _ => {
                let rule = "────────────────────────────────────────";
                let (above, typed) = if why == "spinner" { ("○ Running (cargo test · 12s)", "") } else { ("done", " half written") };
                f.env.herdr.drop_live_pane(&f.pane);
                f.env.herdr.set_screen(&f.pane, &format!("{above}\n{rule}\n>{typed}\n{rule}\n{FOOTER}\n"));
            }
        }
        let queued = f.send("hello", "k1").await;
        f.flush().await;
        assert_eq!(f.status(&queued).await.as_deref(), Some("queued"), "{why}");
        assert!(f.env.herdr.calls_to("pane.send_text").is_empty(), "{why}");
        assert_eq!(crate::lifecycle::agy_insert::held(&f.run), Some(held), "{why}");
        let shown = crate::background_jobs::run_json(app, &Some(f.run_row().await), Some(&f.run))["agy_waiting"]["held"].clone();
        assert_eq!(shown, held, "{why}：泡泡看得到原因");
    }
}

#[tokio::test]
async fn hooks_from_before_the_report_or_from_a_subagent_do_not_hold_the_message() {
    let f = idle_for_half_an_hour().await;
    inbox_event(&f, "PreInvocation", SID, 1900, true).await;
    inbox_event(&f, "PreInvocation", "another-conversation", 60, true).await;
    f.send("hello", "k1").await;
    f.flush().await;
    assert_eq!(f.typed("hello"), 1, "{:?}", crate::lifecycle::agy_insert::held(&f.run));
    assert_eq!(crate::lifecycle::agy_insert::held(&f.run), None);
}

#[tokio::test]
async fn a_screen_that_changes_between_the_two_reads_is_not_typed_into() {
    let f = idle_for_half_an_hour().await;
    let queued = f.send("hello", "k1").await;
    let live = f.env.herdr.live.clone();
    let pane = f.pane.clone();
    let changing = tokio::spawn(async move {
        for n in 0.. {
            live.lock().unwrap().get_mut(&pane).unwrap().transcript.push(format!("line {n}"));
            tokio::time::sleep(std::time::Duration::from_millis(1)).await;
        }
    });
    f.flush().await;
    changing.abort();
    assert_eq!(f.status(&queued).await.as_deref(), Some("queued"));
    assert!(f.env.herdr.calls_to("pane.send_text").is_empty());
}

#[tokio::test]
async fn the_next_message_still_waits_for_a_fresh_report_after_a_restart_however_long_ago_the_last_one_was_typed() {
    let f = fixture().await;
    f.send("one", "k1").await;
    f.flush().await;
    assert_eq!(f.typed("one"), 1);
    let restart_with = |inserted: i64, reported: i64| {
        let f = &f;
        async move {
            sqlx::query("UPDATE codex_steers SET created_at=? WHERE bot_id=?").bind(db::iso_in(-inserted)).bind(&f.bot).execute(&f.app().db).await.unwrap();
            sqlx::query("UPDATE messages SET created_at=? WHERE turn_id=? AND sent_via='supplement'").bind(db::iso_in(-inserted)).bind(&f.turn).execute(&f.app().db).await.unwrap();
            sqlx::query("UPDATE runs SET status_json=json_set(status_json,'$.agm_state_at',?) WHERE id=?").bind(db::iso_in(-reported)).bind(&f.run).execute(&f.app().db).await.unwrap();
            agy_busy::forget_for_test(&f.run);
        }
    };
    restart_with(300, 400).await;
    f.send("two", "k2").await;
    f.flush().await;
    assert_eq!(f.typed("two"), 0, "插話之前的 idle 不算");
    restart_with(5, 10).await;
    f.statusline("idle", 1, json!({})).await;
    agy_busy::forget_for_test(&f.run);
    f.flush().await;
    assert_eq!(f.typed("two"), 1, "狀態沒變的新回報也要存下新的時間");
}

#[tokio::test]
async fn work_that_starts_right_before_typing_stops_the_insert() {
    let rule = "────────────────────────────────────────";
    for spinner in [true, false] {
        let f = fixture().await;
        let queued = f.send("hello", "k1").await;
        let (run, pane, set_screen) = (f.run.clone(), f.pane.clone(), f.env.herdr.set_screen_later());
        let drop_live = f.env.herdr.live.clone();
        let screen = format!("○ Running (cargo test · 1s)\n{rule}\n>\n{rule}\n{FOOTER}\n");
        race_point::arm("delivery_before_typing", &f.bot, move || async move {
            if spinner {
                drop_live.lock().unwrap().remove(&pane);
                set_screen(&pane, &screen);
            } else {
                agy_busy::note_statusline(&run, Some("working"), 1, 0, false);
            }
        });
        f.flush().await;
        assert_eq!(f.status(&queued).await.as_deref(), Some("queued"), "spinner={spinner}");
        assert!(f.env.herdr.calls_to("pane.send_text").is_empty(), "spinner={spinner}");
        let booked: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM codex_steers WHERE bot_id=?").bind(&f.bot).fetch_one(&f.app().db).await.unwrap();
        assert_eq!(booked, 0, "一個字都沒打，帳要撤掉");
    }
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
async fn no_amount_of_waiting_ends_a_turn_that_reported_background_work() {
    for evidence in ["count", "stop"] {
        let f = fixture().await;
        if evidence == "stop" {
            f.statusline("idle", 0, json!({})).await;
            f.stop(false, "first prompt", "WAITING").await;
        }
        f.env.herdr.live_pane(&f.pane, LivePane { notice: None, ..waiting_pane() });
        let handed = queue_awaiting_idle(f.app(), &f.conv, &f.bot, "next job", "next job", "k1", prompt::RelaySrc::trusted(Some("daemon")), &[]).await.unwrap().turn_id;
        for minutes in [5, 11, 59, 61, 600] {
            assert_eq!(idle_sweep(&f, minutes).await, Vec::<String>::new(), "{evidence} {minutes} 分");
        }
        assert!(!poller::test_seams::try_fallback(f.app(), &f.run, Some(&f.turn)).await.unwrap());
        f.flush().await;
        assert_eq!(f.status(&f.turn).await.as_deref(), Some("in_flight"));
        assert_eq!(f.status(&handed).await.as_deref(), Some("queued"));
        assert_eq!(f.typed("next job"), 0);
        tokio::time::sleep(std::time::Duration::from_millis(5)).await;
        f.statusline("idle", 0, json!({})).await;
        assert!(!agy_busy::holds(&f.run, &f.turn), "比證據新的完全閒置回報才解除");
    }
}

#[tokio::test]
async fn the_last_not_idle_stop_survives_a_restart_and_an_older_zero_count_does_not_undo_it() {
    for minutes in [5, 59] {
        let f = fixture().await;
        sqlx::query("UPDATE runs SET status_json=json_set(status_json,'$.task_count',0,'$.agm_state_at',?) WHERE id=?").bind(db::iso_in(-60)).bind(&f.run).execute(&f.app().db).await.unwrap();
        sqlx::query("UPDATE turns SET agy_not_idle_at=NULL WHERE id=?").bind(&f.turn).execute(&f.app().db).await.unwrap();
        agy_busy::forget_for_test(&f.run);
        f.stop(false, "first prompt", "WAITING").await;
        agy_busy::forget_for_test(&f.run);
        f.env.herdr.live_pane(&f.pane, LivePane { notice: None, ..waiting_pane() });
        assert_eq!(idle_sweep(&f, minutes).await, Vec::<String>::new(), "{minutes} 分");
        assert!(!poller::test_seams::try_fallback(f.app(), &f.run, Some(&f.turn)).await.unwrap());
        agy_busy::forget_for_test(&f.run);
        f.hook(json!({"hookEventName": "state", "conversation_id": SID, "agent_state": "idle", "task_count": 0}), Some(db::iso_in(-30))).await;
        assert!(agy_busy::holds(&f.run, &f.turn), "晚到的舊零計數不算");
        f.statusline("idle", 0, json!({})).await;
        agy_busy::forget_for_test(&f.run);
        agy_busy::restore(&f.app().db, &f.run_row().await).await.unwrap();
        assert!(!agy_busy::holds(&f.run, &f.turn), "解除也要存下來");
    }
}

#[tokio::test]
async fn a_late_not_idle_stop_does_not_undo_a_newer_idle_report() {
    let f = fixture().await;
    f.statusline("idle", 0, json!({})).await;
    f.hook(F::stop_payload(false, "first prompt", "MID"), Some(db::iso_in(-20))).await;
    assert!(!agy_busy::holds(&f.run, &f.turn));
    assert_eq!(f.replies(&f.turn).await, ["MID"]);
}

#[tokio::test]
async fn a_finished_turns_last_state_does_not_hold_the_queue_after_a_restart() {
    for how in ["stop", "failed"] {
        let f = fixture().await;
        if how == "stop" {
            f.stop(true, "first prompt", "DONE").await;
            assert_eq!(f.status(&f.turn).await.as_deref(), Some("completed"));
        } else {
            f.stop(false, "first prompt", "WAITING").await;
            sqlx::query("UPDATE turns SET status='failed',completed_at=? WHERE id=?").bind(db::now()).bind(&f.turn).execute(&f.app().db).await.unwrap();
        }
        agy_busy::forget_for_test(&f.run);
        f.env.herdr.live_pane(&f.pane, LivePane { notice: None, ..waiting_pane() });
        f.send("next job", "k1").await;
        f.flush().await;
        assert_eq!(f.typed("next job"), 1, "{how}");
    }
}

#[tokio::test]
async fn unlocking_a_stuck_chat_lets_the_next_message_through() {
    for restart in [false, true] {
        let f = fixture().await;
        f.stop(false, "first prompt", "WAITING").await;
        crate::lifecycle::stop::abort_turns(f.app(), &f.bot).await.unwrap();
        assert_eq!(f.status(&f.turn).await.as_deref(), Some("failed"));
        if restart {
            agy_busy::forget_for_test(&f.run);
        }
        f.send("next job", "k1").await;
        f.flush().await;
        assert_eq!(f.typed("next job"), 1, "restart={restart}");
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
    assert_eq!(shown["tasks"], 1);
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

const SHORTCUTS: &str = "Keyboard shortcuts\n/ commands\nKeyboard: esc close\n";
const SURVEY: &str = " How's the CLI experience so far? Help us improve:\n [1] Good  [2] Fine  [3] Bad  [0] Skip\n? for shortcuts      Gemini 4 Neon · high\n";

#[tokio::test]
async fn an_insert_sends_no_key_when_herdr_says_the_pane_is_busy_though_the_db_says_idle() {
    let f = fixture().await;
    let queued = f.send("hello", "k1").await;
    f.env.herdr.set_agent_status(&f.pane, "working");
    f.flush().await;
    assert_eq!(f.status(&queued).await.as_deref(), Some("queued"));
    assert_eq!(f.typed("hello"), 0);
    assert!(f.env.herdr.calls_to("pane.send_keys").is_empty());
}

#[tokio::test]
async fn an_insert_sends_no_key_when_a_tool_starts_after_the_first_check() {
    let f = fixture().await;
    let queued = f.send("hello", "k1").await;
    let (app, bot) = (f.app().clone(), f.bot.clone());
    race_point::arm("delivery_before_typing", &f.bot, move || async move {
        let at = db::iso_in(0);
        let body = json!({"bot_id": bot, "provider": "agy", "received_at": at, "truncated": false,
            "payload": {"hookEventName": "PreToolUse", "conversationId": SID}});
        sqlx::query("INSERT INTO hook_events (id, bot_id, provider, source, dedupe_key, body_json, received_at, attempts) VALUES (?, ?, 'agy', 'remote', ?, ?, ?, 0)")
            .bind(db::ulid()).bind(&bot).bind(db::ulid()).bind(body.to_string()).bind(&at).execute(&app.db).await.unwrap();
    });
    f.flush().await;
    assert_eq!(f.status(&queued).await.as_deref(), Some("queued"));
    assert_eq!(f.typed("hello"), 0);
    assert!(f.env.herdr.calls_to("pane.send_keys").is_empty());
}

#[tokio::test]
async fn an_insert_sends_no_key_when_the_transcript_grows_after_the_first_check() {
    let f = fixture().await;
    const OWN_SID: &str = "5b1c9a30-2266-4a00-8000-00000000a0f2";
    sqlx::query("UPDATE runs SET native_session_id=? WHERE id=?").bind(OWN_SID).bind(&f.run).execute(&f.app().db).await.unwrap();
    write_transcript(OWN_SID, 86_400);
    let queued = f.send("hello", "k1").await;
    race_point::arm("delivery_before_typing", &f.bot, move || async move {
        write_transcript(OWN_SID, 0);
    });
    f.flush().await;
    assert_eq!(f.status(&queued).await.as_deref(), Some("queued"));
    assert_eq!(f.typed("hello"), 0);
    assert!(f.env.herdr.calls_to("pane.send_keys").is_empty());
}

#[tokio::test]
async fn a_survey_or_shortcuts_screen_is_never_dismissed_with_a_key_while_inserting() {
    for (why, screen) in [("快捷鍵說明", SHORTCUTS), ("問卷", SURVEY)] {
        let f = fixture().await;
        let queued = f.send("hello", "k1").await;
        f.env.herdr.drop_live_pane(&f.pane);
        f.env.herdr.set_screen(&f.pane, screen);
        f.flush().await;
        assert_eq!(f.status(&queued).await.as_deref(), Some("queued"), "{why}");
        assert!(f.env.herdr.calls_to("pane.send_keys").is_empty(), "{why}：不替使用者按 esc／0");
    }
}

#[tokio::test]
async fn a_survey_that_appears_only_after_the_paste_gets_no_key_and_no_retype() {
    let f = fixture().await;
    let queued = f.send("hello", "k1").await;
    let set_screen = f.env.herdr.set_screen_later();
    let drop_live = f.env.herdr.live.clone();
    let pane = f.pane.clone();
    race_point::arm("delivery_after_typing", &f.bot, move || async move {
        drop_live.lock().unwrap().remove(&pane);
        set_screen(&pane, SURVEY);
    });
    f.flush().await;
    assert!(f.env.herdr.calls_to("pane.send_keys").is_empty(), "打完字才出現的問卷也不按 0／backspace：{:?}", f.env.herdr.calls_to("pane.send_keys"));
    assert_ne!(f.status(&queued).await.as_deref(), Some("queued"), "已經打進去了，不能又留在佇列");
}


#[tokio::test]
async fn a_survey_or_draft_that_appears_while_the_spool_is_collected_gets_no_text_and_no_key() {
    let rule = "────────────────────────────────────────";
    for (why, screen) in [("問卷", SURVEY.to_string()), ("草稿", format!("{rule}\n> half written\n{rule}\n{FOOTER}\n"))] {
        let f = fixture().await;
        let queued = f.send("hello", "k1").await;
        let (drop_live, set_screen, pane) = (f.env.herdr.live.clone(), f.env.herdr.set_screen_later(), f.pane.clone());
        race_point::arm("agy_insert_refuse_waiting", &f.bot, move || async move {
            drop_live.lock().unwrap().remove(&pane);
            set_screen(&pane, &screen);
        });
        f.flush().await;
        assert_eq!(f.status(&queued).await.as_deref(), Some("queued"), "{why}");
        assert!(f.env.herdr.calls_to("pane.send_text").is_empty(), "{why}：一個字都不送");
        assert!(f.env.herdr.calls_to("pane.send_keys").is_empty(), "{why}：一個鍵都不按");
    }
}

#[tokio::test]
async fn two_unproven_inserts_with_the_same_text_are_not_confirmed_by_one_pre_invocation() {
    let f = fixture().await;
    for (key, at) in [("same-1", db::iso_in(-30)), ("same-2", db::iso_in(-20))] {
        let msg = db::ulid();
        sqlx::query("INSERT INTO messages (id,conversation_id,turn_id,role,content,source,sent_via,created_at) VALUES (?,?,?,'user','hello','web','supplement',?)")
            .bind(&msg).bind(&f.conv).bind(&f.turn).bind(&at).execute(&f.app().db).await.unwrap();
        sqlx::query("INSERT INTO codex_steers (bot_id,client_request_id,turn_id,text_hash,delivery,message_id,created_at) VALUES (?,?,?,'h','unknown',?,?)")
            .bind(&f.bot).bind(key).bind(&f.turn).bind(&msg).bind(db::now()).execute(&f.app().db).await.unwrap();
    }
    f.hook(json!({"hookEventName": "PreInvocation", "conversationId": SID, "lastUserInput": "hello"}), None).await;
    let deliveries: Vec<String> = sqlx::query_scalar("SELECT delivery FROM codex_steers WHERE bot_id=? ORDER BY client_request_id").bind(&f.bot).fetch_all(&f.app().db).await.unwrap();
    assert_eq!(deliveries, ["unknown", "unknown"]);
    assert!(!f.messages(&f.turn).await.iter().any(|(r, c, _)| r == "system" && c.contains("確認送達")));
}

async fn steerable(f: &F) {
    sqlx::query("UPDATE runs SET agy_send_now = 1, cli_version = '1.5.25' WHERE id = ?").bind(&f.run).execute(&f.app().db).await.unwrap();
}

/// #2341：agy 主對話閒置、還有背景工作（agy_insert 的條件）時，插隊送出不走 steer：回 409 `send_now_agy_waiting_background`，
/// 一個字都不打、回合照跑；字走排隊、由 agy_insert 的守門插話。
#[tokio::test]
async fn a_send_now_while_agy_waits_on_background_is_refused_not_steered() {
    let f = fixture().await;
    steerable(&f).await;
    let err = prompt::prompt_send_now(f.app(), &f.bot, "改方向", "agy-sn-wait", &[], None).await.unwrap_err();
    let LcError::Conflict(body) = err else { panic!("{err:?}") };
    assert_eq!(body["send_now_refused"], "send_now_agy_waiting_background", "{body}");
    assert_eq!(f.typed("改方向"), 0, "沒插隊就一個字都不打");
    assert_eq!(f.status(&f.turn).await.as_deref(), Some("in_flight"));
}

/// #2341：回合還在忙（不是閒置等背景）時才走 steer：字打進 pane，併進同一回合，不開新回合。
#[tokio::test]
async fn a_send_now_during_a_busy_agy_turn_is_steered_into_it() {
    let f = fixture().await;
    f.statusline("working", 0, json!({})).await;
    steerable(&f).await;
    let out = prompt::prompt_send_now(f.app(), &f.bot, "改方向", "agy-sn-busy", &[], None).await.unwrap();
    assert_eq!(out.send_now, Some("steered"));
    assert_eq!(out.turn_id, f.turn);
    assert_eq!(f.typed("改方向"), 1);
}
