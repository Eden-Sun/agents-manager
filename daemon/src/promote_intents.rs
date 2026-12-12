//! 開機補完被打斷的 promote（#355 P4；#248）。
//!
//! promote＝預先複製 transcript → **停 child（回不去）** → 最終同步來源 → 建 user bot（承諾點）→ 種下 session → native resume 啟動 → 收掉 child。
//! handler 在停 child 之前先 commit `promote` intent（payload＝新 bot id、名字、模型、session、複製了哪些檔）。daemon 死掉的話，
//! 開機／主機重連對帳成功後（`recover_host`）檢查世界，**往前補完、不回滾**（使用者 2026-09-20 裁示）：
//!
//! | 世界 | 判斷 |
//! |---|---|
//! | child 還在跑（停 child 從沒發生） | 承諾之前 → 收回複製、`abandoned`，可原樣重送 |
//! | child 已停（或已收掉） | 補完：目標 bot 沒建就建（設定跟 handler 同一份 `user_bot_cfg`）→ 沒種過 session 就種 → 還沒起過就 native resume 起 → 收掉 child → `done` |
//!
//! 每步先驗世界，重跑安全。補不成最多試 [`crate::intents::MAX_ATTEMPTS`] 次（背景退避），用完 `failed` 並同交易推 AGM inbox；
//! 不回滾：child 已停、session 記在它的 run 上，人工或重送同一個請求都接得回。

use crate::config::LOCAL_HOST;
use crate::db;
use crate::intents::{self, Intent};
use crate::lifecycle::{self, StartOpts};
use crate::promote::{CopyIdentities, FileIdentity};
use crate::runners::restart_intents::Outcome;
use crate::state::App;
use serde_json::json;
use std::path::PathBuf;
use std::sync::Arc;

/// 這台主機上還開著的 promote intent 各補一次（內嵌）；補不成的丟背景重試。promote 只支援本機專案。
pub async fn recover_host(app: &Arc<App>, host: &str) {
    if host != LOCAL_HOST {
        return;
    }
    let open = match intents::open(&app.db).await {
        Ok(v) => v,
        Err(e) => {
            tracing::warn!(error = %e, "cannot list open promote intents yet");
            return;
        }
    };
    for i in open.into_iter().filter(|i| i.kind == "promote" && i.host == host) {
        if let Outcome::Retry(why) = drive_once(app, &i.id).await {
            tracing::warn!(intent = %i.id, child = %i.subject_id, error = %why, "interrupted promote could not be completed yet; retrying in the background");
            let (app, id) = (app.clone(), i.id.clone());
            tokio::spawn(Box::pin(async move { retry_loop(&app, &id).await }));
        }
    }
}

async fn retry_loop(app: &Arc<App>, id: &str) {
    for attempt in 0.. {
        tokio::time::sleep(crate::runners::app_ports_p11::recovery_retry_delay(attempt)).await;
        if drive_once(app, id).await == Outcome::Finished {
            return;
        }
        if attempt >= intents::MAX_ATTEMPTS as usize - 1
            && matches!(intents::get(&app.db, id).await, Ok(Some(i)) if is_rollback(&i))
        {
            tracing::warn!(intent = id, "promote rollback remains pending after background retries");
            return;
        }
    }
}

pub(crate) fn spawn_retry(app: Arc<App>, id: String, why: String) {
    tracing::warn!(intent = %id, error = %why, "retrying promote recovery in the background");
    tokio::spawn(Box::pin(async move { retry_loop(&app, &id).await }));
}

fn is_rollback(intent: &Intent) -> bool {
    intent.step.as_deref() == Some("rollback")
}

pub async fn drive_once(app: &Arc<App>, id: &str) -> Outcome {
    let subject = match intents::get(&app.db, id).await {
        Ok(Some(i)) if i.host == LOCAL_HOST && i.kind == "promote" => i.subject_id,
        Ok(_) => return Outcome::Finished,
        Err(e) => return Outcome::Retry(format!("cannot read the intent: {e:#}")),
    };
    let lock = app.bot_lock(&subject).await;
    let _g = lock.lock().await;
    match intents::claim(&app.db, id, &app.boot_id).await {
        Ok(true) => {}
        Ok(false) => match intents::get(&app.db, id).await {
            Ok(Some(i)) if i.status == "running" && i.owner_boot.as_deref() == Some(app.boot_id.as_str()) => {
                tracing::warn!(intent = id, "promote intent was left running by this boot; resuming it");
            }
            Ok(_) => return Outcome::Finished,
            Err(e) => return Outcome::Retry(format!("cannot inspect an unclaimed intent: {e:#}")),
        },
        Err(e) => return Outcome::Retry(format!("cannot claim the intent: {e:#}")),
    }
    let intent = match intents::get(&app.db, id).await {
        Ok(Some(i)) if i.status == "running" && i.host == LOCAL_HOST && i.kind == "promote" => i,
        Ok(_) => return Outcome::Finished,
        Err(e) => return Outcome::Retry(format!("cannot read the claimed intent: {e:#}")),
    };
    if is_rollback(&intent) {
        return attempt_rollback(app, &intent).await;
    }
    if let Some(why) = s(&intent.payload(), "staging_error") {
        match mark_rollback(app, id, &why, None).await {
            Ok(rollback) => return attempt_rollback(app, &rollback).await,
            Err(why) => return Outcome::Retry(why),
        }
    }
    let child = match db::bot(&app.db, &subject).await {
        Ok(child) => child,
        Err(e) => return fail_attempt(app, id, format!("cannot inspect the child: {e:#}")).await,
    };
    if child.as_ref().is_some_and(|c| c.deleted_at.is_none()) {
        match db::active_run(&app.db, &subject).await {
            Ok(Some(_)) => match mark_rollback(app, id, "the child was never stopped", None).await {
                Ok(rollback) => return attempt_rollback(app, &rollback).await,
                Err(why) => return Outcome::Retry(why),
            },
            Ok(None) => {}
            Err(e) => return fail_attempt(app, id, format!("cannot inspect the child's run: {e:#}")).await,
        }
    }
    match resume(app, &intent, child).await {
        Ok(()) => Outcome::Finished,
        Err(why) => fail_attempt(app, id, why).await,
    }
}

async fn mark_rollback(app: &Arc<App>, id: &str, why: &str, published: Option<FileIdentity>) -> Result<Intent, String> {
    let published = published.map(|identity| serde_json::to_string(&identity)).transpose().map_err(|e| e.to_string())?;
    sqlx::query_as(
        "UPDATE intents SET step = 'rollback', last_error = ?, updated_at = ?,
         payload_json = CASE WHEN ? IS NULL THEN payload_json ELSE json_set(payload_json, '$.staged_identity', json(?)) END
         WHERE id = ? AND kind = 'promote' AND host = ? AND status = 'running' AND owner_boot = ?
         RETURNING *",
    )
    .bind(why)
    .bind(db::now())
    .bind(&published)
    .bind(&published)
    .bind(id)
    .bind(LOCAL_HOST)
    .bind(&app.boot_id)
    .fetch_one(&app.db)
    .await
    .map_err(|e| format!("cannot record promote rollback: {e:#}"))
}

pub(crate) fn request_rollback<'a>(
    app: &'a Arc<App>,
    id: &'a str,
    why: &'a str,
    published: Option<FileIdentity>,
) -> impl std::future::Future<Output = bool> + 'a {
    Box::pin(async move {
        let intent = match mark_rollback(app, id, why, published).await {
            Ok(intent) => intent,
            Err(e) => {
                tracing::error!(intent = id, error = %e, "could not record a requested promote rollback");
                return false;
            }
        };
        match attempt_rollback(app, &intent).await {
            Outcome::Finished => true,
            Outcome::InProgress => false,
            Outcome::Retry(e) => {
                spawn_retry(app.clone(), id.to_string(), e);
                false
            }
        }
    })
}

pub(crate) fn retry_rollback_for_child<'a>(
    app: &'a Arc<App>,
    child: &'a str,
) -> impl std::future::Future<Output = Result<bool, anyhow::Error>> + 'a {
    Box::pin(async move {
        let intent: Option<Intent> = sqlx::query_as(
            "SELECT * FROM intents WHERE kind = 'promote' AND subject_id = ? AND host = ?
             AND step = 'rollback' AND status IN ('pending','running','failed')
             ORDER BY created_at DESC, rowid DESC LIMIT 1",
        )
        .bind(child)
        .bind(LOCAL_HOST)
        .fetch_optional(&app.db)
        .await?;
        let Some(intent) = intent else { return Ok(true) };
        if intent.status == "failed" {
            return match attempt_rollback(app, &intent).await {
                Outcome::Finished => Ok(true),
                Outcome::Retry(why) => Err(anyhow::anyhow!(why)),
                Outcome::InProgress => Ok(false),
            };
        }
        spawn_retry(app.clone(), intent.id, "rollback requested again".into());
        Ok(false)
    })
}

fn attempt_rollback<'a>(app: &'a Arc<App>, intent: &'a Intent) -> impl std::future::Future<Output = Outcome> + 'a {
    Box::pin(async move {
        match rollback(app, intent).await {
            Ok(()) => Outcome::Finished,
            Err(why) => {
                match intents::record_failure_on_owned(&app.db, &intent.id, &app.boot_id, &why).await {
                    Ok(_) => Outcome::Retry(why),
                    Err(e) => Outcome::Retry(format!("{why}; cannot record pending rollback: {e:#}")),
                }
            }
        }
    })
}

async fn fail_attempt(app: &Arc<App>, id: &str, why: String) -> Outcome {
    match intents::record_failure(&app.db, id, &why).await {
        Ok(true) => {
            tracing::error!(intent = id, error = %why, "interrupted promote could not be completed; gave up and told AGM");
            Outcome::Finished
        }
        Ok(false) => Outcome::Retry(why),
        Err(e) => {
            match intents::record_failure_on_owned(&app.db, id, &app.boot_id, &why).await {
                Ok(_) => Outcome::Retry(format!("{why}（且記不下失敗：{e:#}）")),
                Err(e2) => Outcome::Retry(format!("{why}（且記不下失敗：{e:#}；改寫回 pending 也失敗：{e2:#}）")),
            }
        }
    }
}

fn s(p: &serde_json::Value, k: &str) -> Option<String> {
    p.get(k).and_then(|v| v.as_str()).map(str::to_string)
}

fn parse_file_identity(payload: &serde_json::Value, key: &str) -> Result<Option<crate::promote::FileIdentity>, String> {
    match payload.get(key) {
        None | Some(serde_json::Value::Null) => Ok(None),
        Some(value) => serde_json::from_value(value.clone()).map(Some).map_err(|e| format!("the promote intent has invalid {key}: {e}")),
    }
}

/// 種下 native resume 要讀的那一列（handler 與開機補完共用）。**`started_at` 與 `ended_at` 必須是同一個值**：
/// 補完靠 `ended_at = started_at` 認出「這列是種的、這顆還沒真的起過」。以前兩欄各叫一次 `db::now()`，
/// 兩次呼叫跨過毫秒邊界時這列就像「起過又停了」，補完跳過 native resume、直接收 child 記 `done`——
/// 目標 bot 從沒起來、transcript 不見也照樣 `done`（#401）。`child_id` 只是測試注入點的鍵。
pub(crate) async fn seed_session_run(pool: &sqlx::SqlitePool, child_id: &str, new_id: &str, session_id: &str, dest: &str) -> sqlx::Result<()> {
    let at = db::now();
    #[cfg(test)]
    crate::race_point::hit("promote_seed", child_id).await;
    #[cfg(not(test))]
    let _ = child_id;
    sqlx::query(
        "INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at, ended_at)
         VALUES (?,?,'stopped','idle',?,?,?,?)",
    )
    .bind(db::ulid())
    .bind(new_id)
    .bind(session_id)
    .bind(dest)
    .bind(&at)
    .bind(&at)
    .execute(pool)
    .await
    .map(|_| ())
}

async fn recorded_source(app: &Arc<App>, p: &serde_json::Value, child_id: &str, session_id: &str) -> Result<String, String> {
    let source = match s(p, "source") {
        Some(path) => Some(path),
        None => sqlx::query_scalar::<_, String>(
            "SELECT transcript_path FROM runs
              WHERE bot_id = ? AND native_session_id = ? AND transcript_path IS NOT NULL
              ORDER BY started_at DESC, rowid DESC LIMIT 1",
        )
        .bind(child_id)
        .bind(session_id)
        .fetch_optional(&app.db)
        .await
        .map_err(|x| x.to_string())?,
    }
    .filter(|path| !path.trim().is_empty())
    .ok_or_else(|| "the promote intent has no recorded source transcript".to_string())?;
    Ok(source)
}

async fn rollback(app: &Arc<App>, intent: &Intent) -> Result<(), String> {
    let p = intent.payload();
    let (Some(new_id), Some(session_id), Some(dest)) = (s(&p, "new_id"), s(&p, "session_id"), s(&p, "dest")) else {
        return Err("the promote intent payload is unreadable".into());
    };
    if new_id == intent.subject_id {
        return Err("the promoted bot is the source bot".into());
    }
    let source = recorded_source(app, &p, &intent.subject_id, &session_id).await?;
    let expected = CopyIdentities {
        source: parse_file_identity(&p, "source_identity")?,
        dest: parse_file_identity(&p, "staged_identity")?,
        companion: parse_file_identity(&p, "companion_identity")?,
    };
    let created: Vec<PathBuf> = match p.get("created") {
        None => Vec::new(),
        Some(value) => serde_json::from_value(value.clone()).map_err(|e| format!("invalid staged entries: {e}"))?,
    };
    if !created.is_empty() && std::path::Path::new(&source) == std::path::Path::new(&dest) {
        return Err("the staged transcript is the source".into());
    }
    crate::promote::stop_and_remove_rollback_bot(app, &new_id).await?;
    let (result, preserved) = tokio::task::spawn_blocking(move || {
        let mut preserved = Vec::new();
        let result = crate::promote::preserve_created(&created, std::path::Path::new(&dest), std::path::Path::new(&source), expected, &mut preserved);
        (result, preserved)
    })
    .await
    .map_err(|e| format!("cannot join transcript rollback: {e}"))?;
    for path in preserved {
        let location = path.to_string_lossy();
        let key = format!("ops_alert:daemon:promote_preserved:{}:{}", intent.id, path.file_name().unwrap_or_default().to_string_lossy());
        let alert = crate::supervisor_inbox::ops_alert_payload(
            "promote_preserved",
            &intent.subject_id,
            json!({"intent_id": intent.id, "preserved_path": location}),
            format!("升級收回後保留對話複本：{location}"),
            "需要查看時請開啟保留路徑。這些檔案不會自動清理。",
        );
        if crate::supervisor_inbox::push_ops_alert(&app.db, &key, Some(&intent.subject_id), &alert)
            .await
            .map_err(|e| format!("cannot notify the supervisor of preserved copy {location}: {e:#}"))?
            .is_some()
        {
            app.emit("supervisor_changed", json!({"ops_alert": key})).await;
        }
    }
    result.map_err(|e| format!("cannot preserve the staged transcript: {e}"))?;
    let finished = sqlx::query(
        "UPDATE intents SET status = 'abandoned', last_error = 'promote rolled back', updated_at = ?
         WHERE id = ? AND kind = 'promote' AND host = ? AND step = 'rollback' AND status IN ('pending','running','failed')",
    )
    .bind(db::now())
    .bind(&intent.id)
    .bind(LOCAL_HOST)
    .execute(&app.db)
    .await
    .map_err(|e| format!("cannot finish promote rollback: {e:#}"))?;
    if finished.rows_affected() != 1 {
        return Err("the promote rollback intent disappeared or changed status".into());
    }
    Ok(())
}

async fn resume(app: &Arc<App>, intent: &Intent, child: Option<db::Bot>) -> Result<(), String> {
    let e = |e: anyhow::Error| format!("db: {e:#}");
    let child_id = intent.subject_id.clone();
    let p = intent.payload();
    let (Some(new_id), Some(name), Some(session_id), Some(dest), Some(project_id)) =
        (s(&p, "new_id"), s(&p, "name"), s(&p, "session_id"), s(&p, "dest"), s(&p, "project_id"))
    else {
        return Err("the promote intent payload is unreadable".into());
    };
    let source = recorded_source(app, &p, &child_id, &session_id).await?;
    let source_identity = parse_file_identity(&p, "source_identity")?;
    let staged_identity = parse_file_identity(&p, "staged_identity")?;
    let model = s(&p, "model");
    let effort = s(&p, "effort");
    let child_live = child.as_ref().is_some_and(|c| c.deleted_at.is_none());

    let (source_path, dest_path, session) = (PathBuf::from(source), PathBuf::from(&dest), session_id.clone());
    tokio::task::spawn_blocking(move || {
        crate::promote::finalize_staged_transcript(&source_path, &dest_path, &session, source_identity, staged_identity)
    })
    .await
    .map_err(|x| format!("cannot join final transcript sync: {x}"))?
    .map_err(|x| format!("cannot finalize the promoted transcript: {x:?}"))?;

    let in_cfg = app.cfg.get().await.projects.iter().any(|q| q.bots.iter().any(|b| b.id.as_deref() == Some(new_id.as_str())));
    let row = db::bot(&app.db, &new_id).await.map_err(e)?;
    if !in_cfg && row.is_none() {
        let Some(child) = child.as_ref() else { return Err("the child is gone and the target bot was never created".into()) };
        let cfg_entry = crate::promote::user_bot_cfg(child, &new_id, &name, &model, &effort);
        let pid = project_id.clone();
        let _identity_admit = crate::identity_fence::admit(LOCAL_HOST, "claude", child.identity.as_deref()).await;
        crate::promote::admit_identity_still_exists(&app, child).await.map_err(|x| format!("cannot create the promoted bot: {x:#}"))?;
        crate::projection::update_and_project(&app.cfg, &app.db, move |cfg| {
            let proj = cfg.projects.iter_mut().find(|q| q.id.as_deref() == Some(pid.as_str())).ok_or_else(|| anyhow::anyhow!("not-in-config"))?;
            proj.bots.push(cfg_entry.clone());
            Ok(())
        })
        .await
        .map_err(|x| format!("cannot create the promoted bot: {x:#}"))?;
    }
    let runs: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM runs WHERE bot_id = ?").bind(&new_id).fetch_one(&app.db).await.map_err(|x| x.to_string())?;
    if runs == 0 {
        seed_session_run(&app.db, &child_id, &new_id, &session_id, &dest).await.map_err(|x| format!("cannot seed the session: {x}"))?;
    }
    let started_before: i64 =
        sqlx::query_scalar("SELECT COUNT(*) FROM runs WHERE bot_id = ? AND (ended_at IS NULL OR ended_at <> started_at)").bind(&new_id).fetch_one(&app.db).await.map_err(|x| x.to_string())?;
    if started_before == 0 {
        lifecycle::start_bot_with(app, &new_id, StartOpts { resume_native: true, resume_required: true, ..Default::default() })
            .await
            .map_err(|x| format!("cannot start the promoted bot: {x:?}"))?;
    }
    if child_live {
        let outcome = crate::child_retire::retire(app, &child_id, "promote_recovered", crate::child_retire::Mode::Explicit)
            .await
            .map_err(|x| format!("cannot retire the child: {x:#}"))?;
        if matches!(outcome, crate::child_retire::Outcome::Retired) {
            crate::api_bot::schedule_retention_after_delete(app);
        }
        lifecycle::purge_bot_dir(app, &child_id, LOCAL_HOST).await;
    }
    app.emit("bot_changed", json!({"bot_id": child_id})).await;
    app.emit("bot_changed", json!({"bot_id": new_id})).await;
    app.emit("project_changed", json!({"project_id": project_id})).await;
    intents::complete(&app.db, &intent.id).await.map_err(|x| format!("{x:#}"))?;
    Ok(())
}
