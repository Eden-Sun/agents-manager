//! 開機補完被打斷的 promote（#355 P4；#248）。

use crate::config::LOCAL_HOST;
use crate::db;
use crate::intents::{self, Intent, PROMOTE_ROLLBACK_STEP};
use crate::lifecycle::{self, StartOpts};
use crate::runners::restart_intents::Outcome;
use crate::state::App;
use serde_json::json;
use std::path::{Path, PathBuf};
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
    for i in open.into_iter().filter(|i| i.kind == "promote") {
        if let Outcome::Retry(why) = drive_once(app, &i.id).await {
            tracing::warn!(intent = %i.id, child = %i.subject_id, error = %why, "interrupted promote could not be completed yet; retrying in the background");
            let (app, id) = (app.clone(), i.id.clone());
            tokio::spawn(async move { retry_loop(&app, &id, false).await });
        }
    }
}

async fn retry_loop(app: &Arc<App>, id: &str, rollback: bool) {
    for attempt in 0.. {
        tokio::time::sleep(crate::runners::app_ports_p11::recovery_retry_delay(attempt)).await;
        if drive_once_with(app, id, rollback).await == Outcome::Finished {
            return;
        }
    }
}

pub(crate) fn spawn_retry(app: Arc<App>, id: String, why: String) {
    tracing::warn!(intent = %id, error = %why, "final transcript sync failed; retrying promote recovery in the background");
    tokio::spawn(async move { retry_loop(&app, &id, false).await });
}

#[cfg(unix)]
pub(crate) async fn rollback_now(
    app: &Arc<App>, id: &str, new_id: &str, created: &[PathBuf], dest: &Path, seed_id: &str,
) -> bool {
    match finish_rollback(app, id, new_id, created, dest, Some(seed_id)).await {
        Ok(()) => true,
        Err(why) => {
            tracing::warn!(intent = id, error = %why, "promote rollback will retry");
            let (app, id) = (app.clone(), id.to_string());
            tokio::spawn(async move { retry_loop(&app, &id, true).await });
            false
        }
    }
}

async fn mark_rollback(app: &Arc<App>, id: &str) -> Result<(), String> {
    let changed = sqlx::query("UPDATE intents SET step = ?, updated_at = ? WHERE id = ? AND kind = 'promote' AND status = 'running' AND owner_boot = ?")
        .bind(PROMOTE_ROLLBACK_STEP)
        .bind(db::now())
        .bind(id)
        .bind(&app.boot_id)
        .execute(&app.db)
        .await.map_err(|e| e.to_string())?.rows_affected();
    if changed != 1 {
        return Err("the rollback intent is no longer owned by this daemon".into());
    }
    Ok(())
}

pub(crate) async fn finish_rollback(
    app: &Arc<App>, id: &str, new_id: &str, created: &[PathBuf], dest: &Path, seed_id: Option<&str>,
) -> Result<(), String> {
    mark_rollback(app, id).await?;
    settle_rollback(app, id, new_id, created, dest, seed_id).await
}

async fn settle_rollback(
    app: &Arc<App>, id: &str, new_id: &str, created: &[PathBuf], dest: &Path, seed_id: Option<&str>,
) -> Result<(), String> {
    crate::promote::roll_back_new_bot(app, new_id, created, dest, seed_id).await?;
    if !intents::abandon(&app.db, id, "promote rolled back").await.map_err(|e| e.to_string())? {
        return Err("the rollback intent could not be completed".into());
    }
    Ok(())
}

pub async fn drive_once(app: &Arc<App>, id: &str) -> Outcome {
    drive_once_with(app, id, false).await
}

async fn drive_once_with(app: &Arc<App>, id: &str, rollback: bool) -> Outcome {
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
        Ok(Some(i)) => i,
        Ok(None) => return Outcome::Finished,
        Err(e) => return Outcome::Retry(format!("cannot read the intent: {e:#}")),
    };
    match resume(app, &intent, rollback).await {
        Ok(outcome) => outcome,
        Err(why) if rollback => Outcome::Retry(why),
        Err(why) => match intents::get(&app.db, id).await {
            Ok(Some(i)) if i.step.as_deref() != Some(PROMOTE_ROLLBACK_STEP) => fail_attempt(app, id, why).await,
            Ok(None) => Outcome::Finished,
            _ => Outcome::Retry(why),
        },
    }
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
pub(crate) async fn seed_session_run(pool: &sqlx::SqlitePool, child_id: &str, new_id: &str, seed_id: &str, session_id: &str, dest: &str) -> sqlx::Result<()> {
    let at = db::now();
    #[cfg(test)]
    crate::race_point::hit("promote_seed", child_id).await;
    #[cfg(not(test))]
    let _ = child_id;
    sqlx::query(
        "INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at, ended_at)
         VALUES (?,?,'stopped','idle',?,?,?,?)",
    )
    .bind(seed_id)
    .bind(new_id)
    .bind(session_id)
    .bind(dest)
    .bind(&at)
    .bind(&at)
    .execute(pool)
    .await
    .map(|_| ())
}

async fn resume(app: &Arc<App>, intent: &Intent, rollback: bool) -> Result<Outcome, String> {
    let e = |e: anyhow::Error| format!("db: {e:#}");
    let child_id = intent.subject_id.clone();
    let p = intent.payload();
    let (Some(new_id), Some(dest)) = (s(&p, "new_id"), s(&p, "dest")) else {
        return Err("the promote intent payload is unreadable".into());
    };
    if new_id == child_id {
        return Err("the child and promoted bot have the same ID".into());
    }
    let lock = app.bot_lock(&child_id).await;
    let _g = lock.lock().await;
    let current = match intents::get(&app.db, &intent.id).await.map_err(e)? {
        Some(cur) if cur.status == "running" && cur.owner_boot.as_deref() == Some(app.boot_id.as_str()) => cur,
        _ => return Ok(Outcome::Finished),
    };
    if rollback || current.step.as_deref() == Some(PROMOTE_ROLLBACK_STEP) {
        return Ok(recover_rollback(app, &intent.id, &new_id, Path::new(&dest), &p).await);
    }
    let child = db::bot(&app.db, &child_id).await.map_err(e)?;
    let child_live = child.as_ref().is_some_and(|c| c.deleted_at.is_none());
    if child_live && db::active_run(&app.db, &child_id).await.map_err(e)?.is_some() {
        return Ok(recover_rollback(app, &intent.id, &new_id, Path::new(&dest), &p).await);
    }

    let (Some(name), Some(session_id), Some(project_id)) = (s(&p, "name"), s(&p, "session_id"), s(&p, "project_id")) else {
        return Err("the promote intent payload is unreadable".into());
    };
    let source = match s(&p, "source") {
        Some(path) => Some(path),
        None => sqlx::query_scalar::<_, String>(
            "SELECT transcript_path FROM runs
              WHERE bot_id = ? AND native_session_id = ? AND transcript_path IS NOT NULL
              ORDER BY started_at DESC, rowid DESC LIMIT 1",
        )
        .bind(&child_id)
        .bind(&session_id)
        .fetch_optional(&app.db)
        .await
        .map_err(|x| x.to_string())?,
    }
    .ok_or_else(|| "the promote intent has no recorded source transcript".to_string())?;
    let source_identity = parse_file_identity(&p, "source_identity")?;
    let staged_identity = parse_file_identity(&p, "staged_identity")?;
    let model = s(&p, "model");
    let effort = s(&p, "effort");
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
        seed_session_run(&app.db, &child_id, &new_id, &db::ulid(), &session_id, &dest).await.map_err(|x| format!("cannot seed the session: {x}"))?;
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
    Ok(Outcome::Finished)
}

async fn recover_rollback(app: &Arc<App>, id: &str, new_id: &str, dest: &Path, payload: &serde_json::Value) -> Outcome {
    let result = async {
        mark_rollback(app, id).await?;
        let created = payload.get("created").and_then(serde_json::Value::as_array)
            .ok_or_else(|| "the promote intent has no recorded staged paths".to_string())?;
        let created: Vec<PathBuf> = created.iter().map(|entry| {
            entry.as_str().map(PathBuf::from).ok_or_else(|| "invalid staged path".to_string())
        }).collect::<Result<_, _>>()?;
        settle_rollback(app, id, new_id, &created, dest, None).await
    }.await;
    result.map_or_else(Outcome::Retry, |()| Outcome::Finished)
}
