//! fleet operator 還原跨專案刪掉的頂層 bot，還原保留刪除前的整份設定（使用者 2026-11-30）。
use super::*;

async fn set_specialist_fields(f: &Fleet, id: &str) {
    let id = id.to_string();
    crate::projection::update_and_project(&f.e.app.cfg, &f.e.app.db, move |cfg| {
            let b = cfg.projects.iter_mut().flat_map(|p| p.bots.iter_mut()).find(|b| b.id.as_deref() == Some(id.as_str())).unwrap();
            b.role = Some("executor".into());
            b.track = Some("ui".into());
            b.runtime_override = Some(json!({"model": "opus", "effort": "high"}));
            b.manager_use = false;
            b.web_search = true;
            Ok(())
        })
        .await
        .unwrap();
}

fn cfg_entry(cfg: &crate::config::ConfigFile, id: &str) -> Option<crate::config::BotCfg> {
    cfg.projects.iter().flat_map(|p| p.bots.iter()).find(|b| b.id.as_deref() == Some(id)).cloned()
}

#[tokio::test]
async fn a_fleet_operator_restores_a_deleted_bot_in_another_project_with_its_settings() {
    let f = fleet_env().await;
    set_fleet_operators(&f.e, &[&f.operator.id]).await;
    set_specialist_fields(&f, &f.target.id).await;
    let before = cfg_entry(&f.e.app.cfg.get().await, &f.target.id).unwrap();
    let r = as_bot(&f.e, &f.operator, "DELETE", &format!("/api/bots/{}", f.target.id), "").await;
    assert!(r.starts_with("HTTP/1.1 2"), "{r}");
    assert!(cfg_entry(&f.e.app.cfg.get().await, &f.target.id).is_none());
    let path = format!("/api/bots/{}/restore", f.target.id);
    let plain = distinct_bot(&f.e, "fleet-restore-plain").await;
    fleet_register(&f.e, &f.e.project_id.clone(), &plain).await;
    assert!(forbidden(&as_bot(&f.e, &plain, "POST", &path, "{}").await), "a plain bot cannot restore across projects");
    let r = as_bot(&f.e, &f.operator, "POST", &path, "{}").await;
    assert!(r.starts_with("HTTP/1.1 200"), "{r}");
    let after = cfg_entry(&f.e.app.cfg.get().await, &f.target.id).expect("config entry is back");
    assert_eq!(after, before, "the whole BotCfg comes back as it was");
    let row = db::bot(&f.e.app.db, &f.target.id).await.unwrap().unwrap();
    assert!(row.deleted_at.is_none());
    assert_eq!((row.role.as_deref(), row.track.as_deref(), row.manager_use), (Some("executor"), Some("ui"), 0));
    assert_eq!(row.runtime_override_json.as_deref().map(|j| serde_json::from_str::<Value>(j).unwrap()), Some(json!({"model": "opus", "effort": "high"})));
    let saved: Option<String> = sqlx::query_scalar("SELECT deleted_cfg_json FROM bots WHERE id = ?").bind(&f.target.id).fetch_one(&f.e.app.db).await.unwrap();
    assert!(saved.is_none(), "the saved entry is cleared once restored");
    assert!(db::active_run(&f.e.app.db, &f.target.id).await.unwrap().is_none(), "restore does not start the bot");
    let again = as_bot(&f.e, &f.operator, "POST", &path, "{}").await;
    assert!(again.starts_with("HTTP/1.1 409"), "a live bot is not restorable: {again}");
}

#[tokio::test]
async fn a_legacy_delete_without_a_saved_entry_restores_from_the_db_columns() {
    let f = fleet_env().await;
    set_specialist_fields(&f, &f.target.id).await;
    let id = f.target.id.clone();
    crate::projection::update_and_project(&f.e.app.cfg, &f.e.app.db, move |cfg| { for p in cfg.projects.iter_mut() { p.bots.retain(|b| b.id.as_deref() != Some(id.as_str())); } Ok(()) }).await.unwrap();
    sqlx::query("UPDATE runs SET state='exited', ended_at=? WHERE bot_id=?").bind(db::now()).bind(&f.target.id).execute(&f.e.app.db).await.unwrap();
    assert!(db::bot(&f.e.app.db, &f.target.id).await.unwrap().unwrap().deleted_at.is_some());
    let resp = restore_bot(State(f.e.app.clone()), Path(f.target.id.clone())).await.unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    let after = cfg_entry(&f.e.app.cfg.get().await, &f.target.id).unwrap();
    assert_eq!((after.role.as_deref(), after.track.as_deref(), after.manager_use), (Some("executor"), Some("ui"), false));
    assert_eq!(after.runtime_override, Some(json!({"model": "opus", "effort": "high"})));
}

#[tokio::test]
async fn a_fleet_operator_cannot_restore_a_child_a_share_bot_or_an_agm_role() {
    let f = fleet_env().await;
    set_fleet_operators(&f.e, &[&f.operator.id]).await;
    let shared = fleet_other_project_bot(&f.e, &f.other_project, "fleet-rs-shared").await;
    sqlx::query("INSERT INTO shared_bots(bot_id,profile,workspace,created_at) VALUES (?,'trusted','/tmp/shared-ws',?)").bind(&shared.id).bind(db::now()).execute(&f.e.app.db).await.unwrap();
    let patrol = fleet_other_project_bot(&f.e, &f.other_project, "fleet-rs-patrol").await;
    crate::supervisor::store::get_or_init(&f.e.app.db).await.unwrap();
    crate::supervisor::store::set_env(&f.e.app.db, &patrol.id, &f.other_project, "/tmp").await.unwrap();
    let child = fleet_other_project_bot(&f.e, &f.other_project, "fleet-rs-child").await;
    sqlx::query("UPDATE bots SET parent_bot_id=?, managed_by='child' WHERE id=?").bind(&f.target.id).bind(&child.id).execute(&f.e.app.db).await.unwrap();
    for victim in [&shared, &patrol, &child] {
        sqlx::query("UPDATE bots SET deleted_at=? WHERE id=?").bind(db::now()).bind(&victim.id).execute(&f.e.app.db).await.unwrap();
        let r = as_bot(&f.e, &f.operator, "POST", &format!("/api/bots/{}/restore", victim.id), "{}").await;
        assert!(forbidden(&r), "{} stays unrestorable: {r}", victim.name);
        assert!(db::bot(&f.e.app.db, &victim.id).await.unwrap().unwrap().deleted_at.is_some());
    }
}

#[tokio::test]
async fn the_deleted_bot_list_shows_only_top_level_user_bots() {
    let f = fleet_env().await;
    let child = fleet_other_project_bot(&f.e, &f.other_project, "fleet-ls-child").await;
    sqlx::query("UPDATE bots SET parent_bot_id=?, managed_by='child', deleted_at=? WHERE id=?").bind(&f.target.id).bind(db::now()).bind(&child.id).execute(&f.e.app.db).await.unwrap();
    sqlx::query("UPDATE bots SET deleted_at=? WHERE id=?").bind(db::now()).bind(&f.target.id).execute(&f.e.app.db).await.unwrap();
    let resp = bot_restore_cfg::list_deleted(State(f.e.app.clone()), Path(f.other_project.clone())).await.unwrap();
    let body = axum::body::to_bytes(resp.into_body(), 1 << 20).await.unwrap();
    let v: Value = serde_json::from_slice(&body).unwrap();
    let ids: Vec<&str> = v["bots"].as_array().unwrap().iter().map(|b| b["id"].as_str().unwrap()).collect();
    assert_eq!(ids, vec![f.target.id.as_str()]);
    assert_eq!(v["bots"][0]["kind"], "claude");
    let r = as_bot(&f.e, &f.operator, "GET", &format!("/api/projects/{}/deleted-bots", f.other_project), "").await;
    assert!(forbidden(&r), "the list is user-only: {r}");
}
