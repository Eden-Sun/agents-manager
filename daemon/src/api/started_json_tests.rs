//! issue #107：`?resume=native` 的回應要照接回的**結論**說，不是看一個 SessionStart 一到就被清掉的暫存欄位。
use super::*;
use crate::testing as tt;

async fn resumed_run(app: &Arc<App>, project_id: &str, name: &str, resume: Option<&str>) -> (String, String) {
    let bot = tt::claude_bot(app, project_id, name).await;
    let run = db::ulid();
    sqlx::query(
        "INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at, resume_session_id)
             VALUES (?,?,'running','idle','ws-1',?,'agent','test',?,?)",
    )
    .bind(&run)
    .bind(&bot.id)
    .bind(format!("pane-{}", bot.id))
    .bind(db::now())
    .bind(resume)
    .execute(&app.db)
    .await
    .unwrap();
    (bot.id, run)
}

async fn session_start(app: &Arc<App>, bot_id: &str, run_id: &str, session: &str) {
    crate::hookrecv::process(
        app,
        &crate::hookrecv::HookBody {
            bot_id: bot_id.to_string(),
            provider: "claude".into(),
            payload: json!({"hook_event_name": "SessionStart", "session_id": session, "source": "resume"}),
            received_at: None,
            truncated: false,
            run_id: Some(run_id.to_string()),
        },
    )
    .await
    .unwrap();
}

fn summary(v: &Value) -> (Value, Value, Value) {
    (v["resumed"].clone(), v["session_id"].clone(), v["resume_outcome"].clone())
}

#[tokio::test]
async fn resumed_reports_the_recorded_outcome_not_the_marker_session_start_clears() {
    let e = tt::env().await;
    let app = e.app.clone();
    let opts = lifecycle::StartOpts { resume_native: true, resume_required: true, ..Default::default() };

    let (bot, run) = resumed_run(&app, &e.project_id, "pending", Some("s-1")).await;
    assert_eq!(summary(&started_json(&app, &run, &opts).await.unwrap()), (json!(true), json!("s-1"), Value::Null));
    session_start(&app, &bot, &run, "s-1").await;
    let marker: Option<String> = sqlx::query_scalar("SELECT resume_session_id FROM runs WHERE id=?").bind(&run).fetch_one(&app.db).await.unwrap();
    assert_eq!(marker, None, "前提：暫存欄位真的被清掉了");
    assert_eq!(summary(&started_json(&app, &run, &opts).await.unwrap()), (json!(true), json!("s-1"), json!("verified")));

    let (bot, run) = resumed_run(&app, &e.project_id, "mismatch", Some("s-2")).await;
    session_start(&app, &bot, &run, "s-brand-new").await;
    assert_eq!(summary(&started_json(&app, &run, &opts).await.unwrap()), (json!(false), Value::Null, json!("mismatch")));

    let (_bot, run) = resumed_run(&app, &e.project_id, "fresh", None).await;
    assert_eq!(summary(&started_json(&app, &run, &opts).await.unwrap()), (json!(false), Value::Null, Value::Null));

    assert_eq!(started_json(&app, &run, &lifecycle::StartOpts::default()).await.unwrap(), json!({"run_id": run}));
}

/// 按「啟動」叫醒睡著的 bot：接不回原對話時 `wake` 會退回開新對話，回應不能照樣說 `resumed:true`。
#[tokio::test]
async fn waking_a_sleeping_bot_that_could_not_resume_says_so() {
    let e = tt::env().await;
    let app = e.app.clone();
    let bot = tt::claude_bot(&app, &e.project_id, "sleeper").await;
    sqlx::query("INSERT INTO bot_sleeps (bot_id, native_session_id, idle_minutes, reason, slept_at) VALUES (?,NULL,90,'idle',?)")
        .bind(&bot.id)
        .bind(db::now())
        .execute(&app.db)
        .await
        .unwrap();
    let resp = start_bot(State(app.clone()), Path(bot.id.clone()), Query(StartQuery { resume: None, session: None, ..Default::default() })).await.unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    let body: Value = serde_json::from_slice(&axum::body::to_bytes(resp.into_body(), 1 << 20).await.unwrap()).unwrap();
    let run = db::active_run(&app.db, &bot.id).await.unwrap().expect("叫醒了");
    assert_eq!(body["run_id"], json!(run.id));
    assert_eq!(body["resumed"], json!(false), "開的是新對話：{body}");
    lifecycle::stop_bot(&app, &bot.id).await.unwrap();
}

/// 睡著的 bot 也一樣：參數不合法就在叫醒之前 400，睡眠列與 run 都不能被動到。
#[tokio::test]
async fn starting_a_sleeping_bot_with_bad_resume_params_is_refused_before_waking() {
    let e = tt::env().await;
    let app = e.app.clone();
    let bot = tt::claude_bot(&app, &e.project_id, "sleeper2").await;
    sqlx::query("INSERT INTO bot_sleeps (bot_id, native_session_id, idle_minutes, reason, slept_at) VALUES (?,NULL,90,'idle',?)")
        .bind(&bot.id)
        .bind(db::now())
        .execute(&app.db)
        .await
        .unwrap();
    let bad = [
        StartQuery { resume: Some("bogus".into()), session: None, ..Default::default() },
        StartQuery { resume: None, session: Some("abc".into()), ..Default::default() },
        StartQuery { resume: Some("native".into()), session: Some("a b".into()), ..Default::default() },
    ];
    for q in bad {
        let err = start_bot(State(app.clone()), Path(bot.id.clone()), Query(q)).await.unwrap_err();
        assert!(matches!(err, LcError::Bad(_)), "{err:?}");
    }
    assert!(db::active_run(&app.db, &bot.id).await.unwrap().is_none(), "不該被叫醒");
    let sleeps: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM bot_sleeps WHERE bot_id = ?").bind(&bot.id).fetch_one(&app.db).await.unwrap();
    assert_eq!(sleeps, 1);
}

#[tokio::test]
async fn state_hides_a_stale_sleep_marker_only_while_the_run_is_starting_or_running() {
    let e = tt::env().await;
    let (bot, run) = resumed_run(&e.app, &e.project_id, "stale-marker", None).await;
    sqlx::query("INSERT INTO bot_sleeps (bot_id, idle_minutes, slept_at) VALUES (?,90,?)")
        .bind(&bot)
        .bind(db::now())
        .execute(&e.app.db)
        .await
        .unwrap();
    for (state, asleep) in [("running", false), ("starting", false), ("stopping", true), ("stopped", true)] {
        sqlx::query("UPDATE runs SET state=? WHERE id=?").bind(state).bind(&run).execute(&e.app.db).await.unwrap();
        let snapshot = state_json(&e.app).await.unwrap();
        let row = snapshot["projects"].as_array().unwrap().iter()
            .flat_map(|project| project["bots"].as_array().unwrap())
            .find(|row| row["id"] == bot).unwrap();
        let supervisor = crate::supervisor::sanitized_state(&e.app).await.unwrap();
        let sanitized = supervisor["bots"].as_array().unwrap().iter().find(|row| row["id"] == bot).unwrap();
        for bot_row in [row, sanitized] {
            let info = bot_row.get("asleep").expect("asleep field");
            if asleep {
                assert_eq!(info["idle_minutes"], 90, "{state}: {bot_row}");
            } else {
                assert!(info.is_null(), "{state}: {bot_row}");
            }
        }
    }
}

#[tokio::test]
async fn a_later_stopped_run_invalidates_an_old_sleep_marker() {
    let e = tt::env().await;
    let (bot, run) = resumed_run(&e.app, &e.project_id, "old-sleep", None).await;
    sqlx::query("UPDATE runs SET state='stopped', native_session_id='new-session', ended_at=? WHERE id=?")
        .bind(db::now()).bind(&run).execute(&e.app.db).await.unwrap();
    sqlx::query("INSERT INTO bot_sleeps (bot_id,native_session_id,idle_minutes,slept_at) VALUES (?,'old-session',90,?)")
        .bind(&bot).bind(db::iso_in(-600)).execute(&e.app.db).await.unwrap();
    let snapshot = state_json(&e.app).await.unwrap();
    let row = snapshot["projects"].as_array().unwrap().iter()
        .flat_map(|project| project["bots"].as_array().unwrap())
        .find(|row| row["id"] == bot).unwrap();
    assert!(row["asleep"].is_null());
    let supervisor = crate::supervisor::sanitized_state(&e.app).await.unwrap();
    let row = supervisor["bots"].as_array().unwrap().iter().find(|row| row["id"] == bot).unwrap();
    assert!(row["asleep"].is_null());
    assert!(!crate::supervisor::idle_sleep::wake(&e.app, &bot, "fixture").await.unwrap());
    assert!(e.herdr.calls_to("agent.start").is_empty());

    sqlx::query("UPDATE runs SET state='exited', agent_status='working' WHERE id=?")
        .bind(&run).execute(&e.app.db).await.unwrap();
    assert!(crate::supervisor::idle_sleep::all_asleep(&e.app).await.contains_key(&bot),
        "a failed starting attempt that reported status did not reach running");
    let conv = db::conversation_id(&e.app.db, &bot).await.unwrap();
    sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'external','completed','ok',?)")
        .bind(db::ulid()).bind(conv).bind(&run).bind(db::now()).execute(&e.app.db).await.unwrap();
    assert!(!crate::supervisor::idle_sleep::all_asleep(&e.app).await.contains_key(&bot),
        "a later exited run that processed a turn reached running");
}

/// #2271 第 8 點：停不下來、run 放回 `running` 時睡眠標記同一個交易清掉；已經 `exited` 的 run 的標記不能被這條路清掉。
#[tokio::test]
async fn a_stop_put_back_to_running_clears_the_sleep_marker_but_an_exited_run_keeps_it() {
    let e = tt::env().await;
    let (bot, run) = resumed_run(&e.app, &e.project_id, "stop-back-sleep", None).await;
    sqlx::query("UPDATE runs SET state='stopping' WHERE id=?").bind(&run).execute(&e.app.db).await.unwrap();
    sqlx::query("INSERT INTO bot_sleeps (bot_id, idle_minutes, slept_at) VALUES (?,90,?)")
        .bind(&bot)
        .bind(db::now())
        .execute(&e.app.db)
        .await
        .unwrap();
    let moved = crate::lifecycle::run_state::transition(&e.app.db, &run, &["stopping"], "running", None).await.unwrap();
    assert!(matches!(moved, crate::lifecycle::run_state::Moved::Applied));
    let left: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM bot_sleeps WHERE bot_id=?").bind(&bot).fetch_one(&e.app.db).await.unwrap();
    assert_eq!(left, 0, "放回 running 之後，舊的睡眠標記不能留著");

    sqlx::query("UPDATE runs SET state='exited' WHERE id=?").bind(&run).execute(&e.app.db).await.unwrap();
    sqlx::query("INSERT INTO bot_sleeps (bot_id, idle_minutes, slept_at) VALUES (?,90,?)")
        .bind(&bot)
        .bind(db::now())
        .execute(&e.app.db)
        .await
        .unwrap();
    let moved = crate::lifecycle::run_state::transition(&e.app.db, &run, &["stopping"], "running", None).await.unwrap();
    assert!(matches!(moved, crate::lifecycle::run_state::Moved::Lost));
    let kept: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM bot_sleeps WHERE bot_id=?").bind(&bot).fetch_one(&e.app.db).await.unwrap();
    assert_eq!(kept, 1, "真的睡著（run 已 exited）的標記不能被清掉");
}
