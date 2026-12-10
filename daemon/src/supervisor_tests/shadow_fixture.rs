//! go-p3 P3-3g（#2506）：Go supervisor 影子回放的 Rust 基準。設定 `AGM_SUPERVISOR_SHADOW_OUT=<目錄>` 跑
//! `cargo test -p agents-managerd supervisor_tests::shadow_fixture -- --nocapture` 才會寫檔，平常這條什麼都不做。
//! 每個場景寫一個 `<名稱>.json`：場景前（init）與場景後（final）整個 DB 的 INSERT 文字、每一步的呼叫與開始時間；
//! Go 端（`godaemon/internal/supervisor/shadow_test.go`）用同一份 init 跑 Go 版，再用 `internal/shadow.DiffDB` 比終態。

use crate::state::App;
use crate::supervisor::controller::{dispatch, on_turn_done, recover_unacked, resume_quota_blocked};
use crate::supervisor::failover::reassign_stale_approvals;
use crate::supervisor::roles::{self, Role};
use crate::supervisor::store;
use crate::supervisor_tests::flow_fixture;
use serde_json::{json, Value};
use std::sync::Arc;

const OUT_ENV: &str = "AGM_SUPERVISOR_SHADOW_OUT";

async fn dump(app: &Arc<App>) -> String {
    let tables: Vec<String> =
        sqlx::query_scalar("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
            .fetch_all(&app.db)
            .await
            .unwrap();
    let mut out = String::new();
    for t in tables {
        let cols: Vec<String> = sqlx::query_scalar(&format!("SELECT name FROM pragma_table_info('{t}') ORDER BY cid"))
            .fetch_all(&app.db)
            .await
            .unwrap();
        if cols.is_empty() {
            continue;
        }
        let expr = cols.iter().map(|c| format!("quote(\"{c}\")")).collect::<Vec<_>>().join("||','||");
        let names = cols.iter().map(|c| format!("\"{c}\"")).collect::<Vec<_>>().join(",");
        let rows: Vec<String> = sqlx::query_scalar(&format!("SELECT {expr} FROM \"{t}\" ORDER BY rowid")).fetch_all(&app.db).await.unwrap();
        for r in rows {
            out.push_str(&format!("INSERT OR REPLACE INTO \"{t}\" ({names}) VALUES ({r});\n"));
        }
    }
    out
}

struct Recorder {
    app: Arc<App>,
    init: String,
    steps: Vec<Value>,
}

impl Recorder {
    async fn new(app: Arc<App>) -> Self {
        let init = dump(&app).await;
        Recorder { app, init, steps: Vec::new() }
    }

    fn begin(&mut self, op: &str, arg: &str) {
        self.steps.push(json!({"op": op, "arg": arg, "at": crate::db::now()}));
    }

    async fn finish(self, name: &str, dir: &std::path::Path) {
        let body = json!({"scenario": name, "steps": self.steps, "init_sql": self.init, "final_sql": dump(&self.app).await});
        std::fs::write(dir.join(format!("{name}.json")), serde_json::to_string_pretty(&body).unwrap() + "\n").unwrap();
    }
}

async fn quota_bot(app: &Arc<App>, id: &str, identity: &str) {
    sqlx::query("INSERT INTO bots (id,project_id,name,kind,identity,hook_token,created_at) VALUES (?,'p',?,'claude',?,?,?)")
        .bind(id)
        .bind(id)
        .bind(identity)
        .bind(format!("tok-{id}"))
        .bind(crate::db::now())
        .execute(&app.db)
        .await
        .unwrap();
}

async fn quota_park(dir: &std::path::Path) {
    let app = flow_fixture::app().await;
    quota_bot(&app, "q1", "cc2").await;
    assert!(crate::quota::seed_limit_hit(&app, "local", "claude:cc2", "2999-01-07T00:00:00Z", "You've reached your limit", None).await);
    let a = store::insert_assignment(&app.db, None, "q1", "crid-park", "做 X", &[], None, true).await.unwrap();
    let mut r = Recorder::new(app.clone()).await;
    r.begin("dispatch", &a.id);
    dispatch(&app, &a.id).await;
    r.finish("quota_park", dir).await;
}

async fn quota_resume(dir: &std::path::Path) {
    let app = flow_fixture::app().await;
    quota_bot(&app, "q2", "cc3").await;
    let a = store::insert_assignment(&app.db, None, "q2", "crid-resume", "做 Y", &[], None, true).await.unwrap();
    sqlx::query("UPDATE supervisor_assignments SET status='quota_blocked', resume_at='2020-01-01T00:00:00Z', updated_at=? WHERE id=?")
        .bind(crate::db::now())
        .bind(&a.id)
        .execute(&app.db)
        .await
        .unwrap();
    let mut r = Recorder::new(app.clone()).await;
    r.begin("resume_quota_blocked", "");
    resume_quota_blocked(&app).await;
    r.finish("quota_resume", dir).await;
}

async fn conflict_fuse(dir: &std::path::Path) {
    let app = flow_fixture::app().await;
    let a = store::insert_assignment(&app.db, None, "w1", "crid-fuse", "做 Z", &[], None, true).await.unwrap();
    let fresh = store::insert_assignment(&app.db, None, "w2", "crid-defer", "做 W", &[], None, true).await.unwrap();
    let since = (chrono::Utc::now() - chrono::Duration::minutes(20)).to_rfc3339_opts(chrono::SecondsFormat::Secs, true);
    sqlx::query("UPDATE supervisor_assignments SET conflict_since=?, busy_rounds=3 WHERE id=?").bind(&since).bind(&a.id).execute(&app.db).await.unwrap();
    let mut r = Recorder::new(app.clone()).await;
    r.begin("dispatch", &a.id);
    dispatch(&app, &a.id).await;
    r.begin("dispatch", &fresh.id);
    dispatch(&app, &fresh.id).await;
    r.finish("conflict_fuse", dir).await;
}

async fn settle_completed(dir: &std::path::Path) {
    let app = flow_fixture::app().await;
    let now = crate::db::now();
    sqlx::query("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('run-w1','w1','running','idle',?)")
        .bind(&now)
        .execute(&app.db)
        .await
        .unwrap();
    let a = store::insert_assignment(&app.db, None, "w1", "crid-settle", "做 T", &[], None, true).await.unwrap();
    let conv = crate::db::conversation_id(&app.db, "w1").await.unwrap();
    sqlx::query("INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at,completed_at) VALUES ('turn-s',?1,'run-w1','web','completed','ok',?2,?2)")
        .bind(&conv)
        .bind(&now)
        .execute(&app.db)
        .await
        .unwrap();
    sqlx::query("INSERT INTO messages (id,conversation_id,turn_id,role,content,source,created_at) VALUES ('msg-s',?,'turn-s','assistant','改好了，測試也過了。','hook',?)")
        .bind(&conv)
        .bind(&now)
        .execute(&app.db)
        .await
        .unwrap();
    store::mark_delivered(&app.db, &a.id, "turn-s", "ok").await.unwrap();
    let mut r = Recorder::new(app.clone()).await;
    r.begin("on_turn_done", "turn-s");
    on_turn_done(&app, "turn-s", "completed").await;
    r.finish("settle_completed", dir).await;
}

async fn notify_gave_up(dir: &std::path::Path) {
    let app = flow_fixture::app().await;
    flow_fixture::configure_responder(&app).await;
    let id = store::push_inbox(
        &app.db,
        "bot_request:w1:x",
        "bot_request",
        None,
        Some("w1"),
        None,
        &json!({"to_role": "responder", "wake": true, "from_bot_id": "w1", "from_name": "fixer", "text": "請核准重建"}),
    )
    .await
    .unwrap()
    .unwrap();
    roles::classify(&app.db).await.unwrap();
    let now = crate::db::now();
    sqlx::query("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-n','resp','running','idle',?)").bind(&now).execute(&app.db).await.unwrap();
    sqlx::query("INSERT INTO conversations (id,bot_id,created_at) VALUES ('c-n','resp',?)").bind(&now).execute(&app.db).await.unwrap();
    sqlx::query("INSERT INTO turns (id,conversation_id,run_id,origin,status,created_at,completed_at) VALUES ('t-n','c-n','r-n','web','completed',?,?)")
        .bind(&now)
        .bind(&now)
        .execute(&app.db)
        .await
        .unwrap();
    roles::mark_delivered(&app.db, &[id.clone()], Role::Responder, "t-n", "ok").await.unwrap();
    sqlx::query("UPDATE supervisor_inbox SET notify_attempts=5, delivered_at='2020-01-01T00:00:00Z' WHERE id=?").bind(&id).execute(&app.db).await.unwrap();
    let mut r = Recorder::new(app.clone()).await;
    r.begin("recover_unacked", "");
    recover_unacked(&app).await;
    r.begin("recover_unacked", "");
    recover_unacked(&app).await;
    r.finish("notify_gave_up", dir).await;
}

async fn failover_reassign(dir: &std::path::Path) {
    let app = flow_fixture::app().await;
    flow_fixture::configure_responder(&app).await;
    for (key, age) in [("approval:a-old:requested", 600), ("approval:a-fresh:requested", 60)] {
        let id = store::push_inbox(&app.db, key, "approval_requested", None, None, None, &json!({"id": key})).await.unwrap().unwrap();
        sqlx::query("UPDATE supervisor_inbox SET role='responder', wake=1, created_at=? WHERE id=?")
            .bind(crate::db::iso_in(-age))
            .bind(&id)
            .execute(&app.db)
            .await
            .unwrap();
    }
    let mut r = Recorder::new(app.clone()).await;
    r.begin("reassign_stale_approvals", "needs_login");
    assert_eq!(reassign_stale_approvals(&app, Some("needs_login")).await, 1);
    r.finish("failover_reassign", dir).await;
}

#[tokio::test]
async fn writes_the_go_shadow_replay_baselines_when_asked() {
    let Ok(out) = std::env::var(OUT_ENV) else { return };
    let dir = std::path::PathBuf::from(out);
    std::fs::create_dir_all(&dir).unwrap();
    quota_park(&dir).await;
    quota_resume(&dir).await;
    conflict_fuse(&dir).await;
    settle_completed(&dir).await;
    notify_gave_up(&dir).await;
    failover_reassign(&dir).await;
}
