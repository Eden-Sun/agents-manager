//! 排程唯讀路由的 bot 範圍（使用者 2026-11-30）：同專案的 bot（child 依 parent 鏈頂端的專案）可讀，
//! AGM 角色與 fleet operator 跨專案可讀；share bot、其他專案的 bot 一律不行。寫入路由仍是 UserOnly。
use super::*;

/// `principal` 能不能讀 `path` 指到的排程（只用在 `UserOrSameProjectBot` 的三條 GET）。
pub(super) async fn allows(app: &Arc<App>, principal: &RequestPrincipal, path: &str) -> Result<bool, LcError> {
    let (caller, may_cross) = match principal {
        RequestPrincipal::Bot(id) => (id.as_str(), true),
        RequestPrincipal::Child { parent_bot_id, .. } => (parent_bot_id.as_str(), false),
        _ => return Ok(false),
    };
    if db::is_share_bot(&app.db, caller).await.map_err(any_err)? {
        return Ok(false);
    }
    if may_cross && (bot_role_may_cross(app, caller).await? || is_fleet_operator(app, caller).await?) {
        return Ok(true);
    }
    let Some(home) = root_project(app, caller).await? else { return Ok(false) };
    let Some(parts) = decoded_bot_path_segments(path) else { return Ok(false) };
    let parts: Vec<&str> = parts.iter().map(String::as_str).collect();
    let target = match parts.as_slice() {
        ["api", "projects", id, "schedules"] => Some(id.to_string()),
        ["api", "schedules", key] | ["api", "schedules", key, "history"] => {
            let id = crate::schedules::store::resolve_key(&app.db, key).await.map_err(any_err)?;
            sqlx::query_scalar("SELECT project_id FROM schedules WHERE id = ?").bind(&id).fetch_optional(&app.db).await.map_err(any_err)?
        }
        _ => None,
    };
    Ok(target.as_deref() == Some(home.as_str()))
}

async fn root_project(app: &Arc<App>, bot_id: &str) -> Result<Option<String>, LcError> {
    sqlx::query_scalar(
        "WITH RECURSIVE up(id, parent, project_id, depth) AS (
             SELECT id, parent_bot_id, project_id, 0 FROM bots WHERE id = ? AND deleted_at IS NULL
             UNION ALL
             SELECT b.id, b.parent_bot_id, b.project_id, up.depth + 1 FROM bots b JOIN up ON b.id = up.parent WHERE up.depth < 16
         )
         SELECT project_id FROM up WHERE parent IS NULL ORDER BY depth DESC LIMIT 1",
    )
    .bind(bot_id)
    .fetch_optional(&app.db)
    .await
    .map_err(any_err)
}
