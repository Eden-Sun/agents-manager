//! 還原 user bot 時重建 config 條目（使用者 2026-11-30）：刪除當下把整份 `BotCfg` 存進 `bots.deleted_cfg_json`，
//! 還原優先用它；舊資料沒有存檔的退回 DB 欄位（role、track、runtime_override_json、manager_use…）。
use super::*;

/// 刪除前的 `BotCfg` 原樣（JSON）；讀不到就是 `None`。
pub(super) async fn snapshot(app: &Arc<App>, project_id: &str, bot_id: &str) -> Option<String> {
    let cfg = app.cfg.get().await;
    let entry = cfg.projects.iter().find(|p| p.id.as_deref() == Some(project_id))?.bots.iter().find(|b| b.id.as_deref() == Some(bot_id))?;
    serde_json::to_string(entry).ok()
}

/// 冪等鍵與 `fork_from` 不帶回：那屬於當初那次建立／第一次啟動。
pub(super) fn rebuild(bot: &db::Bot, saved: Option<&str>) -> Result<crate::config::BotCfg, LcError> {
    if let Some(mut entry) = saved.and_then(|j| serde_json::from_str::<crate::config::BotCfg>(j).ok()) {
        entry.id = Some(bot.id.clone());
        entry.name = bot.name.clone();
        entry.create_request_id = None;
        entry.create_fingerprint = None;
        entry.fork_from = None;
        return Ok(entry);
    }
    let args = serde_json::from_str(&bot.args_json).map_err(|e| LcError::conflict("bot args_json is unreadable; not restoring", json!({"bot_id": bot.id, "error": e.to_string()})))?;
    let env = serde_json::from_str(&bot.env_json).map_err(|e| LcError::conflict("bot env_json is unreadable; not restoring", json!({"bot_id": bot.id, "error": e.to_string()})))?;
    Ok(crate::config::BotCfg {
        id: Some(bot.id.clone()),
        name: bot.name.clone(),
        kind: bot.kind.clone(),
        role: bot.role.clone(),
        track: bot.track.clone(),
        runtime_override: bot.runtime_override_json.as_deref().and_then(|j| serde_json::from_str(j).ok()),
        manager_use: bot.manager_use != 0,
        model: bot.model.clone(),
        effort: bot.effort.clone(),
        fast: bot.fast != 0,
        persona: bot.persona.clone(),
        args,
        autostart: bot.autostart != 0,
        inject_hooks: bot.inject_hooks != 0,
        auto_approve: bot.auto_approve != 0,
        identity: bot.identity.clone(),
        env,
        herdr_session: bot.herdr_session.clone(),
        ..Default::default()
    })
}

/// `GET /api/projects/{id}/deleted-bots`：網頁「已刪除的 bot」列表，只列頂層 user bot，新刪的在前。
pub(crate) async fn list_deleted(State(app): State<Arc<App>>, Path(id): Path<String>) -> Result<Response, LcError> {
    db::project(&app.db, &id).await.map_err(any_err)?.ok_or_else(|| LcError::NotFound("project".into()))?;
    let rows: Vec<(String, String, String, Option<String>, String)> = sqlx::query_as(
        "SELECT id, name, kind, model, deleted_at FROM bots
          WHERE project_id = ? AND deleted_at IS NOT NULL AND managed_by = 'user' AND parent_bot_id IS NULL
          ORDER BY deleted_at DESC, id",
    )
    .bind(&id)
    .fetch_all(&app.db)
    .await
    .map_err(any_err)?;
    let bots: Vec<Value> = rows.into_iter().map(|(id, name, kind, model, deleted_at)| json!({"id": id, "name": name, "kind": kind, "model": model, "deleted_at": deleted_at})).collect();
    Ok(Json(json!({"bots": bots})).into_response())
}
