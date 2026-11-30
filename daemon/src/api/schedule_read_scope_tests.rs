use super::*;
use axum::body::Body;
use axum::http::Request;
use tower::ServiceExt;

struct Fx {
    e: crate::testing::Env,
    other_project: String,
    schedule: String,
}

async fn bot_in(e: &crate::testing::Env, project: &str, name: &str) -> db::Bot {
    crate::testing::claude_bot(&e.app, project, name).await
}

async fn fx() -> Fx {
    let e = crate::testing::env().await;
    let other_project = db::ulid();
    sqlx::query("INSERT INTO projects (id, path, label, host, created_at) VALUES (?,?,?,'local',?)")
        .bind(&other_project).bind(e.dir.join("other").to_string_lossy().to_string()).bind("other").bind(db::now())
        .execute(&e.app.db).await.unwrap();
    let owner = bot_in(&e, &e.project_id, "sched-owner").await;
    let schedule = "sch-read".to_string();
    sqlx::query("INSERT INTO schedules (id, project_id, bot_id, name, prompt, mode, tz, spec_json, created_at, updated_at, code_no) VALUES (?,?,?,?,?,'daily','UTC','{}',?,?,41)")
        .bind(&schedule).bind(&e.project_id).bind(&owner.id).bind("S41").bind("p").bind(db::now()).bind(db::now())
        .execute(&e.app.db).await.unwrap();
    Fx { e, other_project, schedule }
}

async fn call(e: &crate::testing::Env, who: &db::Bot, method: &str, path: &str) -> StatusCode {
    let req = Request::builder()
        .method(method)
        .uri(path)
        .header("Host", "127.0.0.1")
        .header("X-AM-Bot-Id", &who.id)
        .header("X-AM-Bot-Token", &who.hook_token)
        .header("Content-Type", "application/json")
        .body(Body::from(if method == "GET" { "" } else { "{}" }))
        .unwrap();
    e.app.set_startup_ready(true);
    super::router(e.app.clone()).oneshot(req).await.unwrap().status()
}

fn reads(f: &Fx) -> Vec<String> {
    vec![
        format!("/api/projects/{}/schedules", f.e.project_id),
        format!("/api/schedules/{}", f.schedule),
        "/api/schedules/S41".to_string(),
        format!("/api/schedules/{}/history", f.schedule),
    ]
}

#[tokio::test]
async fn a_bot_in_the_same_project_reads_schedules_but_cannot_write_them() {
    let f = fx().await;
    let me = bot_in(&f.e, &f.e.project_id, "lead").await;
    for path in reads(&f) {
        assert_eq!(call(&f.e, &me, "GET", &path).await, StatusCode::OK, "{path}");
    }
    for (method, path) in [
        ("POST", format!("/api/projects/{}/schedules", f.e.project_id)),
        ("POST", format!("/api/projects/{}/schedules/rebind", f.e.project_id)),
        ("PATCH", format!("/api/schedules/{}", f.schedule)),
        ("DELETE", format!("/api/schedules/{}", f.schedule)),
        ("POST", format!("/api/schedules/{}/run", f.schedule)),
    ] {
        assert_eq!(call(&f.e, &me, method, &path).await, StatusCode::FORBIDDEN, "{method} {path}");
    }
}

#[tokio::test]
async fn a_bot_in_another_project_or_a_share_bot_is_refused() {
    let f = fx().await;
    let stranger = bot_in(&f.e, &f.other_project, "stranger").await;
    let shared = bot_in(&f.e, &f.e.project_id, "shared").await;
    sqlx::query("INSERT INTO shared_bots(bot_id,profile,workspace,created_at) VALUES (?,'trusted','/tmp/shared-ws',?)").bind(&shared.id).bind(db::now()).execute(&f.e.app.db).await.unwrap();
    for path in reads(&f) {
        assert_eq!(call(&f.e, &stranger, "GET", &path).await, StatusCode::FORBIDDEN, "other project {path}");
        assert_eq!(call(&f.e, &shared, "GET", &path).await, StatusCode::FORBIDDEN, "share bot {path}");
    }
    assert_eq!(call(&f.e, &stranger, "GET", "/api/schedules/does-not-exist").await, StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn a_child_is_judged_by_its_parents_project() {
    let f = fx().await;
    let parent = bot_in(&f.e, &f.e.project_id, "parent").await;
    let child = bot_in(&f.e, &f.other_project, "parent-kid").await;
    sqlx::query("UPDATE bots SET parent_bot_id=?, managed_by='child' WHERE id=?").bind(&parent.id).bind(&child.id).execute(&f.e.app.db).await.unwrap();
    for path in reads(&f) {
        assert_eq!(call(&f.e, &child, "GET", &path).await, StatusCode::OK, "{path}");
    }
    let foreign_parent = bot_in(&f.e, &f.other_project, "foreign").await;
    let kid = bot_in(&f.e, &f.e.project_id, "foreign-kid").await;
    sqlx::query("UPDATE bots SET parent_bot_id=?, managed_by='child' WHERE id=?").bind(&foreign_parent.id).bind(&kid.id).execute(&f.e.app.db).await.unwrap();
    assert_eq!(call(&f.e, &kid, "GET", &format!("/api/schedules/{}", f.schedule)).await, StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn agm_roles_and_fleet_operators_read_across_projects() {
    let f = fx().await;
    let agm = bot_in(&f.e, &f.other_project, "responder").await;
    crate::supervisor::roles::set_env(&f.e.app.db, crate::supervisor::roles::Role::Responder, &agm.id, &f.other_project, "/tmp").await.unwrap();
    let operator = bot_in(&f.e, &f.other_project, "operator").await;
    let id = operator.id.clone();
    f.e.app.cfg.update(move |cfg| { cfg.agents.fleet_operators = vec![id]; Ok(()) }).await.unwrap();
    for who in [&agm, &operator] {
        for path in reads(&f) {
            assert_eq!(call(&f.e, who, "GET", &path).await, StatusCode::OK, "{} {path}", who.name);
        }
        assert_eq!(call(&f.e, who, "PATCH", &format!("/api/schedules/{}", f.schedule)).await, StatusCode::FORBIDDEN);
    }
}
