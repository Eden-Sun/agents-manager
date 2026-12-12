//! Bulk restart runner: gathers state and performs the selected restarts.

use crate::bulk_restart::{is_candidate, plan, skip_reason, supervisor_last, Cand, Scope, Skip};
use crate::db;
use crate::lifecycle::{self, LcError, StartOpts};
use crate::state::App;
use serde_json::json;
use std::sync::Arc;
use std::time::Duration;

async fn cand_of(app: &Arc<App>, run: &db::Run, bot: &db::Bot) -> anyhow::Result<Cand> {
    let notice = run.update_notice.as_deref().unwrap_or("");
    let may_restart = run.agent_status == "idle"
        && !notice.trim().is_empty()
        && bot.managed_by != "child"
        && bot.parent_bot_id.as_deref().is_none_or(str::is_empty)
        && !crate::runners::app_ports_p11::in_default_session(run)
        && bot.herdr_session.as_deref() != Some("default");
    let mut background_unreadable = false;
    if may_restart {
        let refreshed = crate::runners::background_jobs::refresh(app, run, &bot.kind).await;
        background_unreadable = bot.kind == "muse" && !refreshed;
    }
    Ok(Cand {
        bot_id: bot.id.clone(),
        name: bot.name.clone(),
        kind: bot.kind.clone(),
        managed_by: bot.managed_by.clone(),
        child: bot.managed_by == "child" || bot.parent_bot_id.as_deref().is_some_and(|p| !p.is_empty()),
        state: run.state.clone(),
        agent_status: run.agent_status.clone(),
        has_update: !notice.trim().is_empty(),
        needs_manual_install: matches!(bot.kind.as_str(), "claude" | "codex" | "muse")
            && notice.contains("需安裝"),
        turn_in_flight: db::in_flight_turn(&app.db, &run.id).await?.is_some(),
        default_session: crate::runners::app_ports_p11::in_default_session(run) || bot.herdr_session.as_deref() == Some("default"),
        background_jobs: if background_unreadable { None } else { crate::background_jobs::known(app, &run.id) },
        background_unreadable,
    })
}

/// A scoped request may only select and restart bots while its original host authority remains current.
#[derive(Clone)]
struct ScopedRestart {
    scope: Scope,
    fence: Option<crate::hosts::HostFence>,
}

fn same_authority(left: &ScopedRestart, right: &ScopedRestart) -> bool {
    left.scope == right.scope
        && match (&left.fence, &right.fence) {
            (None, None) => true,
            (Some(a), Some(b)) => a.same_authority(b),
            _ => false,
        }
}

async fn authority_is_current(app: &impl crate::hosts::HostsAccess, request: &ScopedRestart) -> bool {
    match request.fence.as_ref() {
        Some(fence) => fence.conn().name == request.scope.host && app.hosts().is_current(fence).await,
        None => true,
    }
}

pub async fn candidates(app: &Arc<App>, scope: Option<&Scope>) -> anyhow::Result<Vec<Cand>> {
    let mut out = Vec::new();
    for run in db::all_active_runs(&app.db).await? {
        let Some(bot) = db::bot(&app.db, &run.bot_id).await? else { continue };
        if bot.deleted_at.is_some() {
            continue;
        }
        if let Some(s) = scope {
            if bot.kind != s.kind || db::bot_host(&app.db, &bot.id).await? != s.host {
                continue;
            }
        }
        out.push(cand_of(app, &run, &bot).await?);
    }
    Ok(out)
}

/// 輪到這顆真的要重啟前再看一次（計畫是按下去那一刻的快照）。`None`＝還是可以重啟。
/// 讀不到（DB 錯誤）與「不在了」是兩回事：前者不能報成「已經不用重啟」，那會讓人以為更新套上了（#188）。
async fn recheck(app: &Arc<App>, bot_id: &str) -> Option<Skip> {
    let run = match db::active_run(&app.db, bot_id).await {
        Ok(Some(run)) => run,
        Ok(None) => return Some(Skip::NoLongerPending),
        Err(e) => return Some(unreadable(bot_id, "its active run", &e)),
    };
    let bot = match db::bot(&app.db, bot_id).await {
        Ok(Some(bot)) => bot,
        Ok(None) => return Some(Skip::NoLongerPending),
        Err(e) => return Some(unreadable(bot_id, "the bot row", &e)),
    };
    if bot.deleted_at.is_some() {
        return Some(Skip::NoLongerPending);
    }
    let c = match cand_of(app, &run, &bot).await {
        Ok(c) => c,
        Err(e) => return Some(unreadable(bot_id, "its in-flight turn", &e)),
    };
    if !is_candidate(&c) {
        return Some(Skip::NoLongerPending);
    }
    skip_reason(&c)
}

fn unreadable(bot_id: &str, what: &str, e: &dyn std::fmt::Display) -> Skip {
    tracing::warn!(bot = bot_id, error = %e, "could not read {what} at restart time; leaving the bot alone this batch");
    Skip::StateUnreadable
}

/// 這個 daemon（以 `data_dir` 分）正在跑的那一批。同時只准一批：連按兩次、或使用者按一次 AGM 也叫一次，
/// 以前會生出兩份重疊的清單，同一顆 bot 被重啟兩次（review 2026-09-16）。
fn running_batches() -> &'static std::sync::Mutex<std::collections::HashMap<String, Running>> {
    static M: std::sync::OnceLock<std::sync::Mutex<std::collections::HashMap<String, Running>>> = std::sync::OnceLock::new();
    M.get_or_init(Default::default)
}

/// 佔著那一格的批次。
#[derive(Default)]
struct Running {
    batch_id: String,
    /// 還沒輪到的目標（輪到時就拿掉，不管結果）。範圍批次要**證明**被這一批涵蓋才不另開（#566）：
    /// 定清單之前是空的——那時的判斷一律是「沒涵蓋」。
    remaining: std::collections::HashSet<String>,
    /// 排在這一批後面的範圍批次：這一批放掉那一格時接著開（#566）。
    followups: Vec<ScopedRestart>,
    /// Authority of the batch whose candidates were selected at admission time.
    request: Option<ScopedRestart>,
    /// 有人在這一批（範圍批次）跑著時按了不限範圍的重啟、而且有等著的 bot 不在這一批裡：放掉那一格時接著開一批全域的。
    followup_all: bool,
}

/// 這個 daemon 現在有沒有一批在跑；有的話是哪一批（`GET /api/state` 的 `restart_batch`，issue #492）。
///
/// 進度只走 WS，而 `bots_restart_done` 收不到就沒有第二個來源：批次跑到一半 daemon 重啟（那一則永遠不會送），
/// 或客戶端落到全量 resync（`refreshState` 不重播 backlog）時，前端會永遠停在「重啟中 k/N」。
/// 有了這一格，`refreshState` 就能對帳：daemon 說沒有這一批了，手上那個進度就是過期的。
pub fn running_batch(data_dir: &std::path::Path) -> Option<String> {
    running_batches().lock().ok()?.get(&data_dir.display().to_string()).map(|r| r.batch_id.clone())
}

/// 批次結束（含 panic）就放掉；排在後面的範圍批次接著開（#566）。
struct BatchSlot {
    key: String,
    app: Arc<App>,
}

impl Drop for BatchSlot {
    fn drop(&mut self) {
        let (followups, all) = running_batches()
            .lock()
            .unwrap()
            .remove(&self.key)
            .map(|r| (r.followups, r.followup_all))
            .unwrap_or_default();
        if followups.is_empty() && !all {
            return;
        }
        let Ok(rt) = tokio::runtime::Handle::try_current() else {
            tracing::warn!(n = followups.len(), all, "restart batch ended outside the runtime; deferred restarts were dropped");
            return;
        };
        let app = self.app.clone();
        rt.spawn(async move {
            if all {
                match spawn_scoped_request(&app, None).await {
                    Ok(plan) => tracing::info!(status = %plan["restart_status"], batch = %plan["batch_id"], "deferred unscoped restart started"),
                    Err(e) => tracing::warn!(error = %format!("{e:#}"), "deferred unscoped restart could not start"),
                }
            }
            run_followups(app, followups).await;
        });
    }
}

/// 一個一個開；第一個佔住那一格之後，後面的照同一條規則排到它後面（或證明已被涵蓋）。
fn run_followups(app: Arc<App>, followups: Vec<ScopedRestart>) -> futures::future::BoxFuture<'static, ()> {
    Box::pin(async move {
        let mut seen = Vec::new();
        for request in followups {
            if seen.iter().any(|old| same_authority(old, &request)) {
                continue;
            }
            match spawn_scoped_request(&app, Some(request.clone())).await {
                Ok(plan) if plan["restart_status"] == "superseded" => tracing::warn!(
                    kind = %request.scope.kind,
                    host = %request.scope.host,
                    status = "superseded",
                    "deferred scoped restart dropped because its host authority changed"
                ),
                Ok(plan) => tracing::info!(kind = %request.scope.kind, host = %request.scope.host, status = %plan["restart_status"], batch = %plan["batch_id"], "deferred scoped restart started"),
                Err(e) => tracing::warn!(kind = %request.scope.kind, host = %request.scope.host, error = %format!("{e:#}"), "deferred scoped restart could not start"),
            }
            seen.push(request);
        }
    })
}

/// 這一批輪到 `bot_id` 了：不再算它「還排著」。
fn mark_reached(app: &impl crate::capabilities::DataDir, batch_id: &str, bot_id: &str) {
    if let Some(r) = running_batches().lock().unwrap().get_mut(&app.data_dir().display().to_string()) {
        if r.batch_id == batch_id {
            r.remaining.remove(bot_id);
        }
    }
}

fn skip_json(c: &Cand, w: Skip) -> serde_json::Value {
    json!({"bot_id": c.bot_id, "name": c.name, "reason": w.code(), "reason_label": w.label()})
}

/// 只回計畫、背景執行：一顆 `stop_bot` 最久等十秒，同步做會拖爆 HTTP；進度走 WS。
/// 已經有一批在跑：不另開，回那一批的 `batch_id`（`already_running: true`），進度與結果照舊從那一批的事件來。
pub async fn spawn(app: &Arc<App>) -> anyhow::Result<serde_json::Value> {
    spawn_scoped(app, None).await
}

/// [`spawn`]，但候選只取 `scope` 那台主機的那個 kind。同時只准一批的規則照舊（跟不限範圍的共用同一格）。
///
/// 範圍批次遇到已經在跑的一批（#566）：那一批的清單早就定了，**不能**因為「有一批在跑」就當成交出去了。
/// 這個範圍現在該重啟的每一顆都還排在那一批裡 → `already_covered`（回那一批）；否則 → `deferred`，
/// 記在那一批上，它放掉那一格時接著開這個範圍的一批（到時候重新挑，已經被重啟過的不再是候選）。
/// 結果都帶 `restart_status`：`started` / `already_covered` / `deferred`。
pub async fn spawn_scoped(app: &Arc<App>, scope: Option<&Scope>) -> anyhow::Result<serde_json::Value> {
    spawn_scoped_request(app, scope.cloned().map(|scope| ScopedRestart { scope, fence: None })).await
}

/// Scoped restart used by `cli_update`: keep the host authority through admission, execution and #566 follow-ups.
pub async fn spawn_scoped_fenced(
    app: &Arc<App>,
    scope: &Scope,
    fence: &crate::hosts::HostFence,
) -> anyhow::Result<serde_json::Value> {
    spawn_scoped_request(app, Some(ScopedRestart { scope: scope.clone(), fence: Some(fence.clone()) })).await
}

fn superseded_plan(request: &ScopedRestart) -> serde_json::Value {
    json!({
        "batch_id": null,
        "total": 0,
        "planned": [],
        "skipped": [],
        "restart_status": "superseded",
        "reason": "superseded",
        "host": request.scope.host,
        "kind": request.scope.kind,
    })
}

async fn spawn_scoped_request(app: &Arc<App>, request: Option<ScopedRestart>) -> anyhow::Result<serde_json::Value> {
    if let Some(request) = &request {
        if !authority_is_current(app, request).await {
            tracing::warn!(kind = %request.scope.kind, host = %request.scope.host, "scoped restart dropped because its host authority was superseded before candidate selection");
            return Ok(superseded_plan(request));
        }
    }
    let slot_key = app.data_dir.display().to_string();
    let batch_id = db::ulid();
    loop {
        let (existing, running_is_scoped) = {
            let mut running = running_batches().lock().unwrap();
            match running.get(&slot_key) {
                Some(r) => (r.batch_id.clone(), r.request.is_some()),
                None => {
                    running.insert(
                        slot_key.clone(),
                        Running { batch_id: batch_id.clone(), request: request.clone(), ..Default::default() },
                    );
                    break;
                }
            }
        };
        let Some(request) = &request else {
            if running_is_scoped {
                let cands = candidates(app, None).await?;
                let (go, _) = plan(&cands);
                let wanted: Vec<serde_json::Value> = go.iter().map(|c| json!({"bot_id": c.bot_id, "name": c.name})).collect();
                let mut running = running_batches().lock().unwrap();
                let Some(r) = running.get_mut(&slot_key) else { continue };
                if !go.is_empty() && !go.iter().all(|c| r.remaining.contains(&c.bot_id)) {
                    r.followup_all = true;
                    return Ok(json!({"batch_id": r.batch_id, "total": 0, "planned": [], "skipped": [], "already_running": true,
                                     "restart_status": "deferred", "behind_batch_id": r.batch_id, "deferred": wanted}));
                }
            }
            return Ok(json!({"batch_id": existing, "total": 0, "planned": [], "skipped": [], "already_running": true}));
        };
        let cands = candidates(app, Some(&request.scope)).await?;
        if !authority_is_current(app, request).await {
            tracing::warn!(kind = %request.scope.kind, host = %request.scope.host, "scoped restart dropped because its host authority changed during candidate selection");
            return Ok(superseded_plan(request));
        }
        let (go, _) = plan(&cands);
        let wanted: Vec<serde_json::Value> = go.iter().map(|c| json!({"bot_id": c.bot_id, "name": c.name})).collect();
        let mut running = running_batches().lock().unwrap();
        let Some(r) = running.get_mut(&slot_key) else { continue };
        let coverage_authority_matches = request.fence.is_none()
            || r.request.as_ref().is_some_and(|running| same_authority(running, request));
        if coverage_authority_matches && !go.is_empty() && go.iter().all(|c| r.remaining.contains(&c.bot_id)) {
            return Ok(json!({"batch_id": r.batch_id, "total": 0, "planned": [], "skipped": [], "already_running": true,
                             "restart_status": "already_covered", "covered": wanted}));
        }
        if !r.followups.iter().any(|old| same_authority(old, request)) {
            r.followups.push(request.clone());
        }
        return Ok(json!({"batch_id": null, "total": 0, "planned": [], "skipped": [], "restart_status": "deferred",
                         "behind_batch_id": r.batch_id, "deferred": wanted}));
    }
    let slot = BatchSlot { key: slot_key.clone(), app: app.clone() };
    if let Some(request) = &request {
        if !authority_is_current(app, request).await {
            tracing::warn!(kind = %request.scope.kind, host = %request.scope.host, "scoped restart dropped because its host authority changed before candidate selection");
            drop(slot);
            return Ok(superseded_plan(request));
        }
    }
    let cands = candidates(app, request.as_ref().map(|r| &r.scope)).await?;
    if let Some(request) = &request {
        if !authority_is_current(app, request).await {
            tracing::warn!(kind = %request.scope.kind, host = %request.scope.host, "scoped restart dropped because its host authority changed during candidate selection");
            drop(slot);
            return Ok(superseded_plan(request));
        }
    }
    let (go, skipped) = plan(&cands);
    let supervisor = supervisor_bot_id(app).await?;
    if let Some(request) = &request {
        if !authority_is_current(app, request).await {
            tracing::warn!(kind = %request.scope.kind, host = %request.scope.host, "scoped restart dropped because its host authority changed before dispatch");
            drop(slot);
            return Ok(superseded_plan(request));
        }
    }
    let targets = supervisor_last(go.iter().map(|c| (c.bot_id.clone(), c.name.clone())).collect(), supervisor.as_deref());
    let planned: Vec<serde_json::Value> = targets.iter().map(|(id, name)| json!({"bot_id": id, "name": name})).collect();
    let skipped_json: Vec<serde_json::Value> = skipped.iter().map(|(c, w)| skip_json(c, *w)).collect();
    let total = targets.len();
    if let Some(r) = running_batches().lock().unwrap().get_mut(&slot_key) {
        if r.batch_id == batch_id {
            r.remaining = targets.iter().map(|(id, _)| id.clone()).collect();
        }
    }

    if total > 0 {
        let app2 = app.clone();
        let bid = batch_id.clone();
        let skipped_for_task = skipped_json.clone();
        let authority = request.as_ref().and_then(|r| r.fence.clone());
        tokio::spawn(async move {
            let _slot = slot;
            run_batch_with_authority(&app2, &bid, targets, skipped_for_task, supervisor, authority).await
        });
    } else {
        drop(slot);
        app.emit(
            "bots_restart_done",
            json!({"batch_id": batch_id, "ok": [], "failed": [], "skipped": skipped_json}),
        )
        .await;
    }

    Ok(json!({
        "batch_id": batch_id,
        "total": total,
        "planned": planned,
        "skipped": skipped_json,
        "restart_status": "started",
    }))
}

/// 一顆失敗不中斷整批。
#[cfg(test)]
async fn run_batch(
    app: &Arc<App>,
    batch_id: &str,
    targets: Vec<(String, String)>,
    skipped: Vec<serde_json::Value>,
    supervisor: Option<String>,
) {
    run_batch_with_authority(app, batch_id, targets, skipped, supervisor, None).await;
}

async fn run_batch_with_authority(
    app: &Arc<App>,
    batch_id: &str,
    targets: Vec<(String, String)>,
    skipped: Vec<serde_json::Value>,
    supervisor: Option<String>,
    authority: Option<crate::hosts::HostFence>,
) {
    let total = targets.len();
    let mut ok: Vec<serde_json::Value> = Vec::new();
    let mut failed: Vec<serde_json::Value> = Vec::new();
    let mut skipped = skipped;
    for (i, (bot_id, name)) in targets.into_iter().enumerate() {
        let index = i + 1;
        mark_reached(app, batch_id, &bot_id);
        let skip_now = |why: Skip| {
            let row = json!({"bot_id": bot_id, "name": name, "reason": why.code(), "reason_label": why.label()});
            let ev = json!({"batch_id": batch_id, "index": index, "total": total, "bot_id": bot_id, "name": name,
                            "status": "skipped", "reason": why.code(), "reason_label": why.label()});
            (row, ev)
        };
        if let Some(fence) = authority.as_ref() {
            if !app.hosts.is_current(fence).await {
                tracing::warn!(bot = %name, host = %fence.conn().name, reason = Skip::HostSuperseded.code(), "skipped at restart time because the scoped host authority changed");
                let (row, ev) = skip_now(Skip::HostSuperseded);
                app.emit("bots_restart_progress", ev).await;
                skipped.push(row);
                continue;
            }
        }
        if let Some(why) = recheck(app, &bot_id).await {
            tracing::info!(bot = %name, reason = why.code(), "skipped at restart time: its state changed after the plan");
            let (row, ev) = skip_now(why);
            app.emit("bots_restart_progress", ev).await;
            skipped.push(row);
            continue;
        }
        if let Some(fence) = authority.as_ref() {
            if !app.hosts.is_current(fence).await {
                tracing::warn!(bot = %name, host = %fence.conn().name, reason = Skip::HostSuperseded.code(), "skipped after rechecking bot state because the scoped host authority changed");
                let (row, ev) = skip_now(Skip::HostSuperseded);
                app.emit("bots_restart_progress", ev).await;
                skipped.push(row);
                continue;
            }
        }
        app.emit(
            "bots_restart_progress",
            json!({"batch_id": batch_id, "index": index, "total": total,
                   "bot_id": bot_id, "name": name, "status": "restarting"}),
        )
        .await;
        if let Some(fence) = authority.as_ref() {
            if !app.hosts.is_current(fence).await {
                tracing::warn!(bot = %name, host = %fence.conn().name, reason = Skip::HostSuperseded.code(), "skipped before restart because the scoped host authority changed");
                let (row, ev) = skip_now(Skip::HostSuperseded);
                app.emit("bots_restart_progress", ev).await;
                skipped.push(row);
                continue;
            }
        }
        let res = restart_resuming_with_authority(app, &bot_id, authority.as_ref()).await;
        match res {
            Restarted::Busy(why) => {
                if why == Skip::HostSuperseded {
                    tracing::warn!(bot = %name, reason = why.code(), "skipped under the bot lock because the scoped host authority changed");
                } else {
                    tracing::info!(bot = %name, reason = why.code(), "skipped under the bot lock: it got busy after the recheck");
                }
                let (row, ev) = skip_now(why);
                app.emit("bots_restart_progress", ev).await;
                skipped.push(row);
            }
            Restarted::Ok(run_id) => {
                tracing::info!(bot = %name, run = %run_id, "restarted for the claude update (resumed)");
                ok.push(json!({"bot_id": bot_id, "name": name, "run_id": run_id}));
                app.emit(
                    "bots_restart_progress",
                    json!({"batch_id": batch_id, "index": index, "total": total,
                           "bot_id": bot_id, "name": name, "status": "ok"}),
                )
                .await;
            }
            Restarted::Failed(e) => {
                let msg = format!("{e:#}");
                tracing::warn!(bot = %name, error = %msg, "restart for the claude update failed");
                settle_failed_restart(app, &bot_id).await;
                let _ = crate::supervisor_inbox::push_inbox(
                    &app.db,
                    &format!("bot_restart_failed:{batch_id}:{bot_id}"),
                    "bot_restart_failed",
                    None,
                    Some(&bot_id),
                    None,
                    &json!({"batch_id": batch_id, "bot_id": bot_id, "name": name, "error": msg}),
                )
                .await;
                failed.push(json!({"bot_id": bot_id, "name": name, "error": msg}));
                app.emit(
                    "bots_restart_progress",
                    json!({"batch_id": batch_id, "index": index, "total": total,
                           "bot_id": bot_id, "name": name, "status": "failed", "error": msg}),
                )
                .await;
            }
        }
        app.emit("bot_changed", json!({"bot_id": bot_id})).await;
        if supervisor.as_deref() == Some(bot_id.as_str()) {
            tokio::spawn(verify_supervisor_back(app.clone(), bot_id.clone(), name.clone(), batch_id.to_string()));
        }
    }
    app.emit(
        "bots_restart_done",
        json!({"batch_id": batch_id, "ok": ok, "failed": failed, "skipped": skipped}),
    )
    .await;
}

/// 重啟的結果分三種：鎖內再判一次發現它忙起來了（34d24f0 的 409 `not_idle`）不是失敗，是跳過。
enum Restarted {
    Ok(String),
    Busy(Skip),
    Failed(anyhow::Error),
}

/// 排著「閒下來自動重啟」的 bot 輪到時的結果（`update_restart`）。
#[derive(Debug, PartialEq, Eq)]
pub(crate) enum DueOutcome {
    /// 重啟了（旗標可清）。
    Restarted,
    /// 這次還不能重啟（還在忙、畫面底部有背景工作、codex 還沒裝新版…）：旗標留著，等下一次閒置。
    NotYet(&'static str),
    /// 不必再等：更新已套用／bot 不在了／子 agent，或重啟本身失敗（失敗不無限重試）——旗標可清。
    Dropped(&'static str),
}

/// 一鍵重啟的同一條安全路徑，只對一顆：先 `recheck`（還有更新要套、閒置、非子 agent），再在 bot 鎖內重判閒置與背景工作後
/// resume 重啟。**不打斷**忙的 bot：`require_idle`／`refuse_background_jobs` 擋下就回 `NotYet`。
pub(crate) async fn restart_one_when_due(app: &Arc<App>, bot_id: &str) -> DueOutcome {
    match recheck(app, bot_id).await {
        None => {}
        Some(Skip::NoLongerPending) => return DueOutcome::Dropped("no_longer_pending"),
        Some(Skip::Child) => return DueOutcome::Dropped("child"),
        Some(other) => return DueOutcome::NotYet(other.code()),
    }
    match restart_resuming_with_authority(app, bot_id, None).await {
        Restarted::Ok(_) => DueOutcome::Restarted,
        Restarted::Busy(Skip::Child | Skip::NoLongerPending) => DueOutcome::Dropped("no_longer_pending"),
        Restarted::Busy(skip) => DueOutcome::NotYet(skip.code()),
        Restarted::Failed(e) => {
            tracing::warn!(bot = bot_id, error = %e, "scheduled update restart failed; dropping the schedule");
            DueOutcome::Dropped("restart_failed")
        }
    }
}

#[cfg(test)]
async fn restart_resuming(app: &Arc<App>, bot_id: &str) -> Restarted {
    restart_resuming_with_authority(app, bot_id, None).await
}

async fn restart_resuming_with_authority(
    app: &Arc<App>,
    bot_id: &str,
    authority: Option<&crate::hosts::HostFence>,
) -> Restarted {
    #[cfg(test)]
    crate::race_point::hit("bulk_restart_before_lookup", bot_id).await;
    let lookup = db::bot(&app.db, bot_id).await;
    #[cfg(test)]
    crate::race_point::hit("bulk_restart_after_lookup", bot_id).await;
    match lookup {
        Ok(Some(bot)) if bot.managed_by == "child" || bot.parent_bot_id.as_deref().is_some_and(|p| !p.is_empty()) => {
            return Restarted::Busy(Skip::Child);
        }
        Ok(Some(_)) => {}
        Ok(None) => return Restarted::Busy(Skip::NoLongerPending),
        Err(e) => return Restarted::Failed(anyhow::anyhow!("讀不到 bot 的類別，這次沒有動它（重啟要靠它決定走哪一條路）：{e:#}")),
    }
    if let Some(fence) = authority {
        if !app.hosts.is_current(fence).await {
            return Restarted::Busy(Skip::HostSuperseded);
        }
    }
    let opts = StartOpts { resume_native: true, require_idle: true, refuse_background_jobs: true, ..Default::default() };
    let res = match authority {
        Some(fence) => lifecycle::restart_bot_with_host_fence(app, bot_id, opts, fence).await,
        None => lifecycle::restart_bot_with(app, bot_id, opts).await,
    };
    match res {
        Ok(run_id) => Restarted::Ok(run_id),
        Err(e) => match busy_skip(&e) {
            Some(skip) => Restarted::Busy(skip),
            None => Restarted::Failed(why(e)),
        },
    }
}

/// 鎖內那一次閒置判斷擋下來的（409 `not_idle`），照 `busy` 對回跳過的理由。其他錯誤不是「忙」。
fn busy_skip(e: &LcError) -> Option<Skip> {
    let LcError::Conflict(v) = e else { return None };
    let reason = v.get("reason").and_then(|x| x.as_str());
    if reason == Some("host_superseded") {
        return Some(Skip::HostSuperseded);
    }
    if reason != Some("not_idle") { return None; }
    let busy = v.get("busy").and_then(|x| x.as_str()).unwrap_or_default();
    if let Some(n) = busy.strip_prefix("background_jobs:").and_then(|n| n.parse::<u32>().ok()) {
        return Some(Skip::BackgroundJobs(n));
    }
    Some(match busy {
        "working" => Skip::Working,
        "blocked" => Skip::Blocked,
        "turn_in_flight" => Skip::TurnInFlight,
        "not_running" => Skip::NotRunning,
        "background_jobs" => v
            .get("background_jobs")
            .and_then(serde_json::Value::as_u64)
            .and_then(|n| u32::try_from(n).ok())
            .filter(|n| *n > 0)
            .map(Skip::BackgroundJobs)
            .unwrap_or(Skip::UnknownStatus),
        _ => Skip::UnknownStatus,
    })
}

/// Read straight off the row: `get_or_init` would create a supervisor the user never asked for.
/// 讀不到是錯誤，不是「沒有總管」：不知道誰是總管，就排不出「它最後重啟」，也不會替它排回來的檢查（#188）。
async fn supervisor_bot_id(app: &impl crate::capabilities::Db) -> anyhow::Result<Option<String>> {
    Ok(sqlx::query_scalar::<_, Option<String>>("SELECT bot_id FROM supervisors LIMIT 1")
        .fetch_optional(app.db())
        .await?
        .flatten()
        .filter(|s| !s.is_empty()))
}

/// Supervisor goes last: it repairs the others, so it must be up while they restart.
async fn settle_failed_restart(app: &Arc<App>, bot_id: &str) {
    let (run, bot) = match (db::active_run(&app.db, bot_id).await, db::bot(&app.db, bot_id).await) {
        (Ok(Some(run)), Ok(Some(bot))) => (run, bot),
        (Ok(_), Ok(_)) => return,
        (run, bot) => {
            let why = run.err().or_else(|| bot.err());
            tracing::warn!(bot = bot_id, error = ?why, "could not read the run after a failed restart; leaving it for reconcile");
            return;
        }
    };
    if !lifecycle::run_alive(app, &run, &bot).await {
        tracing::warn!(bot = %bot.name, run = %run.id, "restart failed and left a run with no live pane; ending it");
        lifecycle::mark_run_exited(app, &run.id, "restart for the claude update failed").await;
        app.emit_bot_status(bot_id).await;
    }
}

/// Retry once and record it in the inbox: the bot that would otherwise notice is this one.
async fn verify_supervisor_back(app: Arc<App>, bot_id: String, name: String, batch_id: String) {
    verify_supervisor_back_with(app, bot_id, name, batch_id, SUPERVISOR_WINDOW, SUPERVISOR_POLL).await
}

async fn verify_supervisor_back_with(app: Arc<App>, bot_id: String, name: String, batch_id: String, window: Duration, poll: Duration) {
    let mut waited = Duration::ZERO;
    while waited < window {
        tokio::time::sleep(poll).await;
        waited += poll;
        if !supervisor_still_wanted(&app, &bot_id).await {
            tracing::info!(bot = %name, "supervisor restart verification dropped: the supervisor is no longer wanted running (user stop or re-setup)");
            return;
        }
        if supervisor_is_back(&app, &bot_id).await {
            tracing::info!(bot = %name, secs = waited.as_secs(), "supervisor is back after the update restart");
            return;
        }
    }
    tracing::warn!(bot = %name, "supervisor did not come back within 60s of the update restart; starting it once more");
    settle_failed_restart(&app, &bot_id).await;
    let _g = crate::runners::app_ports_p11::supervisor_lock().await;
    if !supervisor_still_wanted(&app, &bot_id).await {
        tracing::info!(bot = %name, "supervisor restart retry cancelled: the supervisor is no longer wanted running");
        return;
    }
    let res = match db::active_run(&app.db, &bot_id).await {
        Ok(Some(run)) => Ok(run.id),
        _ => lifecycle::start_bot_with(&app, &bot_id, StartOpts { resume_native: true, ..Default::default() }).await.map_err(why),
    };
    let (ok, error) = match &res {
        Ok(_) => (true, None),
        Err(e) => (false, Some(format!("{e:#}"))),
    };
    tracing::info!(bot = %name, ok, ?error, "supervisor restart retry finished");
    let _ = crate::supervisor_inbox::push_inbox(
        &app.db,
        &format!("supervisor_restart_retry:{batch_id}"),
        "supervisor_restart_retry",
        None,
        Some(&bot_id),
        None,
        &json!({"batch_id": batch_id, "bot_id": bot_id, "name": name, "ok": ok, "error": error}),
    )
    .await;
    app.emit("bot_changed", json!({"bot_id": bot_id})).await;
}

/// 這顆現在還是「該跑著的總管」嗎：`supervisors` 列仍指著它、而且 `desired_running != 0`。讀不到當成不是（不確定就不啟動：
/// 這是延遲補啟動，讀不到時寧可少啟動一次——看門狗本來就會照同一個意圖處理）。
async fn supervisor_still_wanted(app: &impl crate::capabilities::Db, bot_id: &str) -> bool {
    match sqlx::query_scalar::<_, i64>("SELECT desired_running FROM supervisors WHERE bot_id = ? LIMIT 1").bind(bot_id).fetch_optional(app.db()).await {
        Ok(Some(d)) => d != 0,
        Ok(None) => false,
        Err(e) => {
            tracing::warn!(bot = bot_id, error = %e, "could not read the supervisor's intent; not starting it from the delayed verifier");
            false
        }
    }
}

async fn supervisor_is_back(app: &(impl crate::capabilities::Db + crate::capabilities::HerdrRoutes + crate::hosts::HostsAccess), bot_id: &str) -> bool {
    let Ok(Some(run)) = db::active_run(app.db(), bot_id).await else { return false };
    if run.state != "running" {
        return false;
    }
    let Ok(Some(bot)) = db::bot(app.db(), bot_id).await else { return false };
    lifecycle::run_alive(app, &run, &bot).await
}

const SUPERVISOR_WINDOW: Duration = Duration::from_secs(60);
const SUPERVISOR_POLL: Duration = Duration::from_secs(5);

/// `LcError` 沒有 `Display`，批次失敗要給人看，攤成一句話。
fn why(e: LcError) -> anyhow::Error {
    let s = match e {
        LcError::NotFound(what) => format!("找不到 {what}"),
        LcError::Upstream(m) | LcError::Bad(m) => m,
        LcError::Conflict(v)
        | LcError::BadValue(v)
        | LcError::NotFoundValue(v)
        | LcError::Unprocessable(v)
        | LcError::Forbidden(v)
        | LcError::Unavailable(v)
        | LcError::Uncommitted(v) => v
            .get("reason")
            .or_else(|| v.get("message"))
            .and_then(|x| x.as_str())
            .map(str::to_string)
            .unwrap_or_else(|| v.to_string()),
    };
    anyhow::anyhow!(s)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn cand(name: &str, kind: &str, state: &str, status: &str, has_update: bool, in_flight: bool) -> Cand {
        Cand {
            bot_id: format!("b-{name}"),
            name: name.into(),
            kind: kind.into(),
            managed_by: "user".into(),
            child: false,
            state: state.into(),
            agent_status: status.into(),
            has_update,
            needs_manual_install: false,
            turn_in_flight: in_flight,
            default_session: false,
            background_jobs: Some(0),
            background_unreadable: false,
        }
    }

    #[test]
    fn working_and_blocked_are_skipped() {
        let cands = vec![
            cand("idle-1", "claude", "running", "idle", true, false),
            cand("busy", "claude", "running", "working", true, false),
            cand("asking", "claude", "running", "blocked", true, false),
            cand("idle-2", "claude", "running", "idle", true, false),
        ];
        let (go, skip) = plan(&cands);
        assert_eq!(go.iter().map(|c| c.name.as_str()).collect::<Vec<_>>(), ["idle-1", "idle-2"]);
        assert_eq!(
            skip.iter().map(|(c, w)| (c.name.as_str(), w.code())).collect::<Vec<_>>(),
            [("busy", "working"), ("asking", "blocked")]
        );
    }

    /// herdr 報 idle 但 §4.3 備援還沒收掉回合。
    #[test]
    fn an_in_flight_turn_is_skipped_even_when_idle() {
        let cands = vec![cand("mid-turn", "claude", "running", "idle", true, true)];
        let (go, skip) = plan(&cands);
        assert!(go.is_empty());
        assert_eq!(skip[0].1, Skip::TurnInFlight);
    }

    #[test]
    fn unstable_runs_are_skipped() {
        let cands = vec![
            cand("booting", "claude", "starting", "idle", true, false),
            cand("dying", "claude", "stopping", "idle", true, false),
            cand("dunno", "claude", "running", "unknown", true, false),
        ];
        let (go, skip) = plan(&cands);
        assert!(go.is_empty());
        assert_eq!(
            skip.iter().map(|(_, w)| w.code()).collect::<Vec<_>>(),
            ["not_running", "not_running", "unknown_status"]
        );
    }

    #[test]
    fn non_candidates_are_not_reported_at_all() {
        let cands = vec![
            cand("gk", "grok", "running", "working", true, false),
            cand("cl-no-update", "claude", "running", "idle", false, false),
            cand("cl-yes", "claude", "running", "idle", true, false),
        ];
        let (go, skip) = plan(&cands);
        assert_eq!(go.iter().map(|c| c.name.as_str()).collect::<Vec<_>>(), ["cl-yes"]);
        assert!(skip.is_empty(), "{skip:?}");
        assert!(!is_candidate(&cands[0]));
        assert!(!is_candidate(&cands[1]));
    }

    /// 2026-09-22：codex 磁碟上已裝好新版（notice 含「已安裝」）跟 claude 一樣可以進批次——
    /// 以前整個 kind 被擋在候選之外，這種已經能重啟套用的也一起消失在 header 上。
    #[test]
    fn a_codex_with_the_update_already_installed_joins_the_batch_like_claude() {
        let cx = cand("cx", "codex", "running", "idle", true, false);
        assert!(is_candidate(&cx));
        let (go, skip) = plan(std::slice::from_ref(&cx));
        assert_eq!(go.iter().map(|c| c.name.as_str()).collect::<Vec<_>>(), ["cx"]);
        assert!(skip.is_empty());
    }

    /// codex 新版還沒裝（notice 含「需安裝」）：**是候選**（header 要看得到），但重啟了也換不到任何
    /// 東西，所以跳過並講清楚原因，不是像 claude 那樣直接排進批次，也不是整顆消失。
    #[test]
    fn a_codex_that_still_needs_a_manual_install_is_skipped_with_a_clear_reason() {
        let cx = Cand { needs_manual_install: true, ..cand("cx", "codex", "running", "idle", true, false) };
        assert!(is_candidate(&cx));
        let (go, skip) = plan(std::slice::from_ref(&cx));
        assert!(go.is_empty());
        assert_eq!(skip[0].1, Skip::NeedsManualInstall);
    }

    #[test]
    fn a_claude_that_still_needs_a_manual_install_is_not_restarted() {
        let claude = Cand {
            needs_manual_install: true,
            ..cand("claude", "claude", "running", "idle", true, false)
        };
        assert!(is_candidate(&claude), "持續安裝提示仍是 header 候選");
        let (go, skip) = plan(std::slice::from_ref(&claude));
        assert!(go.is_empty());
        assert_eq!(skip[0].1, Skip::NeedsManualInstall);
    }
    /// muse（#2561）：有通知才是候選，既有的跳過規則全部照用。
    #[test]
    fn a_muse_with_the_update_on_disk_joins_the_batch_under_the_same_skip_rules() {
        let cands = [
            cand("ready", "muse", "running", "idle", true, false),
            cand("no-notice", "muse", "running", "idle", false, false),
            cand("busy", "muse", "running", "working", true, false),
            cand("asking", "muse", "running", "blocked", true, false),
            cand("mid-turn", "muse", "running", "idle", true, true),
            Cand { child: true, ..cand("kid", "muse", "running", "idle", true, false) },
            Cand { background_jobs: Some(1), ..cand("bg", "muse", "running", "idle", true, false) },
            Cand { default_session: true, ..cand("mine", "muse", "running", "idle", true, false) },
            Cand { needs_manual_install: true, ..cand("not-installed", "muse", "running", "idle", true, false) },
        ];
        let (go, skip) = plan(&cands);
        assert_eq!(go.iter().map(|c| c.name.as_str()).collect::<Vec<_>>(), ["ready"]);
        assert_eq!(
            skip.iter().map(|(c, w)| (c.name.as_str(), w.code())).collect::<Vec<_>>(),
            [
                ("busy", "working"),
                ("asking", "blocked"),
                ("mid-turn", "turn_in_flight"),
                ("kid", "child"),
                ("bg", "background_jobs"),
                ("mine", "default_session"),
                ("not-installed", "needs_manual_install"),
            ]
        );
    }

    #[test]
    fn a_muse_whose_background_evidence_could_not_be_read_is_skipped_as_unreadable_last() {
        let unreadable = Cand { background_jobs: None, background_unreadable: true, ..cand("muse-x", "muse", "running", "idle", true, false) };
        let (go, skip) = plan(std::slice::from_ref(&unreadable));
        assert!(go.is_empty());
        assert_eq!(skip[0].1, Skip::StateUnreadable);
        assert_eq!(skip[0].1.code(), "state_unreadable");
        let working = Cand { background_jobs: None, background_unreadable: true, ..cand("muse-w", "muse", "running", "working", true, false) };
        assert_eq!(plan(std::slice::from_ref(&working)).1[0].1, Skip::Working);
        let blocked = Cand { background_jobs: None, background_unreadable: true, ..cand("muse-b", "muse", "running", "blocked", true, false) };
        assert_eq!(plan(std::slice::from_ref(&blocked)).1[0].1, Skip::Blocked);
    }

    #[tokio::test]
    async fn a_muse_whose_background_evidence_fails_to_read_is_skipped_even_with_a_zero_old_count() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let (bot, run) = pending_bot(&env, "muse-x", "muse", "muse 有新版 1.5.0（這個 run 跑的是 1.4.28），已安裝，重啟套用").await;
        crate::background_jobs::record(&mut app.background_jobs.lock().unwrap(), &run, 0);
        assert_eq!(recheck(&app, &bot).await, Some(Skip::StateUnreadable));
        let plan = spawn(&app).await.unwrap();
        assert_eq!(plan["total"], 0, "{plan}");
        let skipped = plan["skipped"].as_array().unwrap();
        assert_eq!(skipped.len(), 1, "{plan}");
        assert_eq!(skipped[0]["bot_id"], bot);
        assert_eq!(skipped[0]["reason"], "state_unreadable", "{plan}");
    }

    /// 2026-09-22：子 agent 列在跳過名單，理由 `child`，由父 bot 用 herdr 重開（推翻 2026-09-12 的「子 agent 也進來」）。
    #[test]
    fn children_are_listed_as_skipped_not_restarted() {
        let kid = Cand { managed_by: "child".into(), child: true, ..cand("kid", "claude", "running", "idle", true, false) };
        let mine = cand("mine", "claude", "running", "idle", true, false);
        let cands = [kid, mine];
        let (go, skip) = plan(&cands);
        assert_eq!(go.iter().map(|c| c.name.as_str()).collect::<Vec<_>>(), ["mine"]);
        assert_eq!(skip.iter().map(|(c, w)| (c.name.as_str(), *w)).collect::<Vec<_>>(), [("kid", Skip::Child)]);
        assert_eq!(Skip::Child.code(), "child");
    }

    /// 畫面底部標著 1 個背景 shell 的 claude 畫面（#714 的固定樣本）。
    fn background_screen() -> String {
        std::fs::read_to_string(format!("{}/../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-background-shell.txt", env!("CARGO_MANIFEST_DIR"))).unwrap()
    }

    /// #767：回合結束、agent 閒置，但畫面底部還標著背景工作（#714）——重啟一退 CLI，背景 shell／終端跟著沒了。
    /// 跳過，理由 `background_jobs`、label 帶數字；數字是 0 或**還沒觀察過**（daemon 剛重啟、巡邏還沒輪到）時沒有證據，不擋。
    #[test]
    fn a_bot_with_background_work_is_skipped_but_an_unobserved_one_is_not() {
        let busy = Cand { background_jobs: Some(2), ..cand("bg", "claude", "running", "idle", true, false) };
        let none = cand("none", "claude", "running", "idle", true, false);
        let unknown = Cand { background_jobs: None, ..cand("unknown", "claude", "running", "idle", true, false) };
        let cands = [busy, none, unknown];
        let (go, skip) = plan(&cands);
        assert_eq!(go.iter().map(|c| c.name.as_str()).collect::<Vec<_>>(), ["none", "unknown"], "沒有證據不擋");
        assert_eq!(skip.len(), 1);
        assert_eq!(skip[0].1, Skip::BackgroundJobs(2));
        assert_eq!(skip[0].1.code(), "background_jobs");
        assert_eq!(skip[0].1.label(), "背景執行中（2）");
        let working = Cand { background_jobs: Some(1), ..cand("w", "claude", "running", "working", true, false) };
        assert_eq!(skip_reason(&working), Some(Skip::Working));
    }

    /// #767：計畫時就跳過，進 `skipped`（reason／reason_label 給前端直接顯示）；沒觀察過的照樣排進去。
    #[tokio::test]
    async fn the_plan_skips_a_bot_whose_pane_still_has_background_work() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let (busy, busy_run) = pending_bot(&env, "bg", "claude", "Update installed · Restart to update").await;
        let (fresh, _) = pending_bot(&env, "fresh", "claude", "Update installed · Restart to update").await;
        env.herdr.set_screen(&format!("pane-{busy}"), &background_screen());
        let _ = busy_run;
        let plan = spawn(&app).await.unwrap();
        let skipped = plan["skipped"].as_array().unwrap();
        let row = skipped.iter().find(|r| r["bot_id"] == busy).unwrap_or_else(|| panic!("背景工作在跑的要進 skipped：{plan}"));
        assert_eq!(row["reason"], "background_jobs", "{plan}");
        assert_eq!(row["reason_label"], "背景執行中（1）", "{plan}");
        assert!(plan["planned"].as_array().unwrap().iter().any(|p| p["bot_id"] == fresh), "沒觀察過的不擋：{plan}");
        assert!(!plan["planned"].as_array().unwrap().iter().any(|p| p["bot_id"] == busy), "{plan}");
    }

    /// #767：計畫之後、輪到它之前才開始跑背景工作（recheck 那一次要擋下）：跳過、不是失敗，也不動它的 run。
    #[tokio::test]
    async fn background_work_that_starts_after_the_plan_is_caught_at_restart_time() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let (first, _) = pending_bot(&env, "first", "claude", "Update installed · Restart to update").await;
        let (late, late_run) = pending_bot(&env, "late", "claude", "Update installed · Restart to update").await;
        let events = collect_restart_events(&app);
        let release = hold_batch_at(&first);
        let plan = spawn(&app).await.unwrap();
        assert!(plan["planned"].as_array().unwrap().iter().any(|p| p["bot_id"] == late), "計畫時它還是乾淨的：{plan}");
        env.herdr.set_screen(&format!("pane-{late}"), &background_screen());
        release.send(()).unwrap();
        assert!(
            crate::testing::eventually!(events.lock().unwrap().iter().any(|(k, d)| k == "bots_restart_done" && d["batch_id"] == plan["batch_id"])),
            "{:?}",
            events.lock().unwrap()
        );
        let evs = events.lock().unwrap().clone();
        let skip = evs.iter().find(|(k, d)| k == "bots_restart_progress" && d["bot_id"] == late && d["status"] == "skipped").unwrap_or_else(|| panic!("{evs:?}"));
        assert_eq!(skip.1["reason"], "background_jobs");
        assert_eq!(skip.1["reason_label"], "背景執行中（1）");
        assert!(!evs.iter().any(|(k, d)| k == "bots_restart_progress" && d["bot_id"] == late && d["status"] == "restarting"), "不能動它：{evs:?}");
        assert_eq!(db::active_run(&app.db, &late).await.unwrap().map(|r| r.id), Some(late_run), "它的 run 沒被動過");
    }

    /// A fresh Stop hook can arrive after bulk recheck but before the locked stop transition. The
    /// final lifecycle gate must still skip the bot instead of killing its newly reported work.
    #[tokio::test]
    async fn a_fresh_hook_report_after_recheck_still_skips_the_bulk_restart() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let (bot_id, run_id) = pending_bot(&env, "late-hook", "claude", "Update installed · Restart to update").await;
        let run = db::run(&app.db, &run_id).await.unwrap().unwrap();
        let hook_app = app.clone();
        crate::race_point::arm("stop_before_stopping", &bot_id, move || async move {
            crate::runners::background_hook::on_stop(
                &hook_app,
                &run,
                &json!({"background_tasks": [{"id": "agent-1", "type": "subagent", "status": "running", "description": "review"}]}),
            )
            .await;
        });

        match restart_resuming(&app, &bot_id).await {
            Restarted::Busy(Skip::BackgroundJobs(1)) => {}
            Restarted::Busy(reason) => panic!("new background work must be reported, got {}", reason.code()),
            Restarted::Ok(_) => panic!("new background work must not be restarted"),
            Restarted::Failed(e) => panic!("new background work is a skip, not a failure: {e:#}"),
        }
        assert_eq!(db::active_run(&app.db, &bot_id).await.unwrap().map(|r| r.id), Some(run_id), "the bot run stays live");
        assert!(!env.herdr.methods().iter().any(|m| m == "agent.send_keys" || m == "pane.close"), "background work must not be interrupted");
    }

    /// 最後一次畫面檢查之後、真正拿 bot 鎖之前，背景 shell 仍可能剛好啟動；鎖內必須再看一次，不能只依賴外面的 recheck。
    #[tokio::test]
    async fn background_work_that_starts_after_the_final_recheck_is_caught_under_the_bot_lock() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let (bot, run) = pending_bot(&env, "late-after-recheck", "claude", "Update installed · Restart to update").await;
        let quiet = std::fs::read_to_string(format!("{}/../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-no-background-shell.txt", env!("CARGO_MANIFEST_DIR"))).unwrap();
        env.herdr.set_screen(&format!("pane-{bot}"), &quiet);
        let set_screen = env.herdr.set_screen_later();
        let pane = format!("pane-{bot}");
        let busy = background_screen();
        crate::race_point::arm("bulk_restart_before_lookup", &bot, move || async move {
            set_screen(&pane, &busy);
        });

        let events = collect_restart_events(&app);
        let plan = spawn(&app).await.unwrap();
        assert!(plan["planned"].as_array().unwrap().iter().any(|p| p["bot_id"] == bot), "the initial read is clean: {plan}");
        assert!(
            crate::testing::eventually!(events.lock().unwrap().iter().any(|(k, d)| k == "bots_restart_done" && d["batch_id"] == plan["batch_id"])),
            "{:?}",
            events.lock().unwrap()
        );
        let evs = events.lock().unwrap().clone();
        let skip = evs.iter().find(|(k, d)| k == "bots_restart_progress" && d["bot_id"] == bot && d["status"] == "skipped");
        assert!(skip.is_some(), "background work began after the last outside-lock read and must be skipped: {evs:?}");
        assert_eq!(skip.unwrap().1["reason"], "background_jobs");
        assert_eq!(db::active_run(&app.db, &bot).await.unwrap().map(|r| r.id), Some(run), "the run with the new background shell is untouched");
    }

    /// A user can start work after the lifecycle guard but before stop commits `stopping`; refresh at the stop boundary too.
    #[tokio::test]
    async fn background_work_that_starts_after_the_locked_guard_is_caught_before_stop_commits() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let (bot, run) = pending_bot(&env, "late-before-stop-commit", "claude", "Update installed · Restart to update").await;
        let quiet = std::fs::read_to_string(format!("{}/../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-no-background-shell.txt", env!("CARGO_MANIFEST_DIR"))).unwrap();
        env.herdr.set_screen(&format!("pane-{bot}"), &quiet);
        let set_screen = env.herdr.set_screen_later();
        let pane = format!("pane-{bot}");
        let busy = background_screen();
        crate::race_point::arm("stop_before_stopping", &bot, move || async move {
            set_screen(&pane, &busy);
        });

        let events = collect_restart_events(&app);
        let plan = spawn(&app).await.unwrap();
        assert!(plan["planned"].as_array().unwrap().iter().any(|p| p["bot_id"] == bot), "the initial read is clean: {plan}");
        assert!(
            crate::testing::eventually!(events.lock().unwrap().iter().any(|(k, d)| k == "bots_restart_done" && d["batch_id"] == plan["batch_id"])),
            "{:?}",
            events.lock().unwrap()
        );
        let evs = events.lock().unwrap().clone();
        let skip = evs.iter().find(|(k, d)| k == "bots_restart_progress" && d["bot_id"] == bot && d["status"] == "skipped");
        assert!(skip.is_some(), "background work began after the lifecycle guard; stop must still be refused: {evs:?}");
        assert_eq!(skip.unwrap().1["reason"], "background_jobs");
        assert_eq!(db::active_run(&app.db, &bot).await.unwrap().map(|r| r.id), Some(run), "the old run is untouched");
    }

    /// #767 的缺口：背景工作數是巡邏（每 30 秒一輪）記下的。回合剛結束、背景工作剛丟出去的那幾秒，帳上不是「沒看過」就是
    /// 上一輪「看過、是 0」——按 ⌃⌃ 照樣把它的長工作殺掉。計畫時與輪到時對要動的那幾顆現場讀一次畫面，不靠 30 秒前的帳。
    #[tokio::test]
    async fn a_stale_or_missing_background_count_is_refreshed_from_the_screen_before_deciding() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let screen = background_screen();
        let (stale, stale_run) = pending_bot(&env, "stale", "claude", "Update installed · Restart to update").await;
        let (unseen, _) = pending_bot(&env, "unseen", "claude", "Update installed · Restart to update").await;
        let (clean, clean_run) = pending_bot(&env, "clean", "claude", "Update installed · Restart to update").await;
        let quiet = std::fs::read_to_string(format!("{}/../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-no-background-shell.txt", env!("CARGO_MANIFEST_DIR"))).unwrap();
        crate::background_jobs::record(&mut app.background_jobs.lock().unwrap(), &stale_run, 0);
        crate::background_jobs::record(&mut app.background_jobs.lock().unwrap(), &clean_run, 0);
        env.herdr.set_screen(&format!("pane-{stale}"), &screen);
        env.herdr.set_screen(&format!("pane-{unseen}"), &screen);
        env.herdr.set_screen(&format!("pane-{clean}"), &quiet);

        let plan = spawn(&app).await.unwrap();
        let reason = |id: &str| plan["skipped"].as_array().unwrap().iter().find(|r| r["bot_id"] == id).map(|r| r["reason"].clone());
        assert_eq!(reason(&stale), Some(serde_json::json!("background_jobs")), "上一輪看過 0、現在畫面有背景工作：{plan}");
        assert_eq!(reason(&unseen), Some(serde_json::json!("background_jobs")), "沒看過的，現場讀得到就有證據了：{plan}");
        assert_eq!(reason(&clean), None, "畫面乾淨的照常重啟：{plan}");
        assert!(plan["planned"].as_array().unwrap().iter().any(|p| p["bot_id"] == clean), "{plan}");
    }

    /// SPEC §6.5.1：重啟會關掉使用者的終端（2026-09-12 review #4）。
    #[test]
    fn a_bot_in_the_users_default_session_is_skipped() {
        let mine = Cand { default_session: true, ..cand("mine", "claude", "running", "idle", true, false) };
        let (go, skip) = plan(std::slice::from_ref(&mine));
        assert!(go.is_empty());
        assert_eq!(skip[0].1, Skip::DefaultSession);
        assert_eq!(skip[0].1.code(), "default_session");
    }

    #[test]
    fn a_busy_child_is_skipped_for_being_a_child_first() {
        let kid = Cand { managed_by: "child".into(), child: true, ..cand("kid", "claude", "running", "working", true, false) };
        let (go, skip) = plan(std::slice::from_ref(&kid));
        assert!(go.is_empty());
        assert_eq!(skip[0].1, Skip::Child);
    }

    #[test]
    fn the_supervisor_is_restarted_last() {
        let t = |ids: &[&str]| ids.iter().map(|i| (i.to_string(), format!("n-{i}"))).collect::<Vec<_>>();
        let order = |v: Vec<(String, String)>| v.into_iter().map(|(id, _)| id).collect::<Vec<_>>();
        assert_eq!(order(supervisor_last(t(&["a", "agm", "b", "c"]), Some("agm"))), ["a", "b", "c", "agm"]);
        assert_eq!(order(supervisor_last(t(&["a", "b"]), Some("agm"))), ["a", "b"]);
        assert_eq!(order(supervisor_last(t(&["agm", "a"]), None)), ["agm", "a"]);
    }

    #[tokio::test]
    async fn a_failed_restart_leaves_no_dead_run_and_tells_the_supervisor() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let bot = db::ulid();
        sqlx::query(
            "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, identity, created_at)
             VALUES (?,?,'alfa','claude','[]',0,1,'tok','nope',?)",
        )
        .bind(&bot)
        .bind(&env.project_id)
        .bind(db::now())
        .execute(&app.db)
        .await
        .unwrap();
        let run = crate::testing::fake_run(&app, &bot).await;
        sqlx::query("UPDATE runs SET update_notice='Update installed · Restart to update' WHERE id=?").bind(&run).execute(&app.db).await.unwrap();

        run_batch(&app, "batch-1", vec![(bot.clone(), "alfa".into())], vec![], None).await;

        assert!(db::active_run(&app.db, &bot).await.unwrap().is_none(), "no run is left behind for a bot that did not come back");
        let inbox = crate::runners::app_ports_p11::test_helpers::supervisor_store_inbox(&app.db, 50).await.unwrap();
        let ev = inbox.iter().find(|e| e.kind == "bot_restart_failed").expect("the supervisor is told");
        assert_eq!(ev.bot_id.as_deref(), Some(bot.as_str()));
    }

    /// review 2026-09-16（上一輪 #5）：計畫之後、輪到它之前，AGM 派了工或使用者打了字，它就在回合中了。
    /// 以前 `run_batch` 照計畫硬重啟，把回合連同 in-flight turn 一起砍掉；現在輪到它時重看一次，改記成跳過。
    #[tokio::test]
    async fn a_bot_that_got_busy_after_the_plan_is_skipped_not_restarted() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let bot = crate::testing::claude_bot(&app, &env.project_id, "alfa").await;
        let run = crate::testing::fake_run(&app, &bot.id).await;
        sqlx::query("UPDATE runs SET update_notice='Update installed · Restart to update', agent_status='working' WHERE id=?")
            .bind(&run)
            .execute(&app.db)
            .await
            .unwrap();
        let mut events = app.subscribe();

        run_batch(&app, "batch-busy", vec![(bot.id.clone(), "alfa".into())], vec![], None).await;

        assert_eq!(db::active_run(&app.db, &bot.id).await.unwrap().map(|r| r.id), Some(run), "回合中的 bot 不能被重啟");
        let mut done = None;
        while let Ok(ev) = events.try_recv() {
            if ev.kind == "bots_restart_done" {
                done = Some(ev.data);
            }
        }
        let done = done.expect("done 一定會送");
        assert_eq!(done["ok"].as_array().unwrap().len(), 0);
        assert_eq!(done["skipped"][0]["reason"], "working", "{done}");
        assert_eq!(recheck(&app, &bot.id).await, Some(Skip::Working));
        sqlx::query("UPDATE runs SET update_notice=NULL, agent_status='idle' WHERE bot_id=?").bind(&bot.id).execute(&app.db).await.unwrap();
        assert_eq!(recheck(&app, &bot.id).await, Some(Skip::NoLongerPending));
    }

    /// header 一鍵升級 codex（`cli_update`）只重啟那台主機的 codex：claude 與別台的 codex 就算也帶著更新，也不在這一批。
    #[tokio::test]
    async fn a_scoped_batch_only_sees_that_kind_on_that_host() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let mk = |name: &'static str, kind: &'static str, notice: &'static str| {
            let (app, pid) = (app.clone(), env.project_id.clone());
            async move {
                let b = crate::testing::claude_bot(&app, &pid, name).await;
                sqlx::query("UPDATE bots SET kind=? WHERE id=?").bind(kind).bind(&b.id).execute(&app.db).await.unwrap();
                let run = crate::testing::fake_run(&app, &b.id).await;
                sqlx::query("UPDATE runs SET update_notice=? WHERE id=?").bind(notice).bind(&run).execute(&app.db).await.unwrap();
                b.id
            }
        };
        let installed = "codex 有新版 0.157.0（這個 run 跑的是 0.155.1），已安裝，重啟套用";
        mk("cx", "codex", installed).await;
        mk("cl", "claude", "Update installed · Restart to update").await;
        let far = mk("cx-far", "codex", installed).await;
        let pid = db::ulid();
        sqlx::query("INSERT INTO projects (id, path, label, host, created_at) VALUES (?, '/x', 'far', 'far', ?)")
            .bind(&pid)
            .bind(db::now())
            .execute(&app.db)
            .await
            .unwrap();
        sqlx::query("UPDATE bots SET project_id=? WHERE id=?").bind(&pid).bind(&far).execute(&app.db).await.unwrap();

        let scope = Scope { kind: "codex".into(), host: "local".into() };
        let names = |v: Vec<Cand>| v.into_iter().map(|c| c.name).collect::<Vec<_>>();
        assert_eq!(names(candidates(&app, Some(&scope)).await.unwrap()), ["cx"]);
        assert_eq!(names(candidates(&app, None).await.unwrap()).len(), 3, "不限範圍的照舊全收");
        let plan = spawn_scoped(&app, Some(&Scope { kind: "codex".into(), host: "nowhere".into() })).await.unwrap();
        assert_eq!(plan["total"], 0, "那台沒有 codex：空批次");
    }

    /// A deferred cli-update restart must keep the authority captured on A. Repointing the same
    /// host name to B before the follow-up runs must not select B's bot.
    #[tokio::test]
    async fn a_deferred_scoped_restart_does_not_follow_a_repointed_host() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let host = "restart-repoint";
        let host_cfg = |ssh: &str| crate::config::HostCfg { name: host.into(), ssh: ssh.into(), herdr_session: "test".into(), ..Default::default() };
        app.hosts.insert_remote_for_test(host_cfg("target-a")).await;
        let original_fence = app.hosts.fence(host).await.expect("A is configured");
        assert!(app.hosts.is_current(&original_fence).await);

        let project_id = db::ulid();
        sqlx::query("INSERT INTO projects (id, path, label, host, created_at) VALUES (?, '/repoint', 'repoint', ?, ?)")
            .bind(&project_id)
            .bind(host)
            .bind(db::now())
            .execute(&app.db)
            .await
            .unwrap();
        let bot = crate::testing::claude_bot(&app, &project_id, "codex-on-b").await;
        sqlx::query("UPDATE bots SET kind='codex' WHERE id=?").bind(&bot.id).execute(&app.db).await.unwrap();
        let run = crate::testing::fake_run(&app, &bot.id).await;
        sqlx::query("UPDATE runs SET herdr_session='test', update_notice='codex update installed; restart to apply' WHERE id=?")
            .bind(&run)
            .execute(&app.db)
            .await
            .unwrap();

        let scope = Scope { kind: "codex".into(), host: host.into() };
        let key = app.data_dir.display().to_string();
        running_batches().lock().unwrap().insert(
            key.clone(),
            Running { batch_id: "batch-before-repoint".into(), ..Default::default() },
        );
        let queued = spawn_scoped_fenced(&app, &scope, &original_fence).await.unwrap();
        assert_eq!(queued["restart_status"], "deferred", "前一批要先佔住重啟名額：{queued}");

        app.hosts.replace_remote_for_test(&app, host_cfg("target-b")).await;
        assert!(!app.hosts.is_current(&original_fence).await, "H 現在指向 B，A 的 fence 已失效");
        let followups = running_batches().lock().unwrap().remove(&key).expect("前一批仍佔著名額").followups;
        assert_eq!(followups.len(), 1, "#566 deferred 保留一份同範圍 follow-up");
        assert_eq!(followups[0].scope, scope);
        assert!(followups[0].fence.as_ref().is_some_and(|f| f.same_authority(&original_fence)), "deferred follow-up must retain A's authority");
        run_followups(app.clone(), followups).await;

        let followup_batch = running_batches().lock().unwrap().get(&key).map(|r| r.batch_id.clone());
        assert!(followup_batch.is_none(), "已失效的 A fence 不得用 H 名稱替 B 開批次，得到 {followup_batch:?}");
        assert_eq!(db::active_run(&app.db, &bot.id).await.unwrap().map(|r| r.id), Some(run), "B 的 bot 不可被 A 的 deferred restart 停掉");
    }

    /// 34d24f0 讓 restart 在 bot 鎖內再判一次閒置、不閒置回 409 `not_idle`。那是「輪到它時忙起來了」，
    /// 要記成跳過（理由照 `busy`），不能落到 `failed`、推 `bot_restart_failed` 去叫醒人。
    #[test]
    fn a_not_idle_refusal_under_the_lock_is_a_skip_not_a_failure() {
        let conflict = |busy: &str| LcError::conflict("not_idle", json!({"bot_id": "b", "busy": busy}));
        assert_eq!(busy_skip(&conflict("working")), Some(Skip::Working));
        assert_eq!(busy_skip(&conflict("blocked")), Some(Skip::Blocked));
        assert_eq!(busy_skip(&conflict("turn_in_flight")), Some(Skip::TurnInFlight));
        assert_eq!(busy_skip(&conflict("not_running")), Some(Skip::NotRunning));
        assert_eq!(busy_skip(&conflict("???")), Some(Skip::UnknownStatus));
        assert_eq!(busy_skip(&LcError::conflict("default_session", json!({}))), None);
        assert_eq!(busy_skip(&LcError::Upstream("herdr down".into())), None);
    }

    /// 同時只准一批：第二次按下去拿到正在跑的那一批，不另開一份重疊的清單。
    #[tokio::test]
    async fn a_second_batch_while_one_is_running_joins_the_first() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let key = app.data_dir.display().to_string();
        running_batches().lock().unwrap().insert(key.clone(), Running { batch_id: "batch-first".into(), ..Default::default() });
        let second = spawn(&app).await.unwrap();
        assert_eq!(second["batch_id"], "batch-first");
        assert_eq!(second["already_running"], true);
        assert_eq!(second["total"], 0);
        drop(BatchSlot { key: key.clone(), app: app.clone() });
        assert!(!running_batches().lock().unwrap().contains_key(&key), "批次結束就放掉");
        let third = spawn(&app).await.unwrap();
        assert_ne!(third["batch_id"], "batch-first");
        assert!(third.get("already_running").is_none());
        assert!(!running_batches().lock().unwrap().contains_key(&key), "空批次不佔著");
    }

    /// 第一次讀 bot（決定走哪一條重啟路）壞掉、下一次 DB 已經好了：#188 的窗口。
    fn first_bot_read_fails(app: &Arc<App>, bot_id: &str) {
        let (a, b) = (app.clone(), app.clone());
        crate::race_point::arm("bulk_restart_before_lookup", bot_id, move || async move { crate::testing::make_table_unreadable(&a, "bots").await });
        crate::race_point::arm("bulk_restart_after_lookup", bot_id, move || async move { crate::testing::make_table_readable(&b, "bots").await });
    }

    async fn mark_update_pending(app: &Arc<App>, run_id: &str) {
        sqlx::query("UPDATE runs SET update_notice='Update installed · Restart to update' WHERE id=?").bind(run_id).execute(&app.db).await.unwrap();
    }

    /// #188 驗收一：子 agent 的第一次 bot 查詢失敗、下一次已經恢復——不得改走一般 `restart_bot_with`（會關掉父 agent 開的 pane），
    /// 這顆記成失敗、什麼都不動。（`restart_bot_with` 自己也拒絕 child，所以連「錯走了、被擋下」都要分得出來：訊息得是讀不到分類。）
    #[tokio::test]
    async fn a_child_whose_bot_row_cannot_be_read_fails_instead_of_being_restarted_as_a_regular_bot() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let kid = crate::lifecycle::restart_kind_tests::live_child(&env, "ui").await;
        first_bot_read_fails(&app, &kid.id);

        match restart_resuming(&app, &kid.id).await {
            Restarted::Failed(e) => {
                let msg = format!("{e:#}");
                assert!(msg.contains("讀不到 bot 的類別"), "失敗要說是讀不到分類，不是別的原因：{msg}");
            }
            Restarted::Ok(_) => panic!("讀不到分類，這顆不能被重啟"),
            Restarted::Busy(_) => panic!("讀不到分類是失敗，不是跳過"),
        }
        crate::lifecycle::restart_kind_tests::assert_child_untouched(&env, &kid).await;
        assert!(matches!(restart_resuming(&app, &kid.id).await, Restarted::Busy(Skip::Child)));
    }

    /// 驗收二：child 只走原地重啟、一般 bot 照舊 stop + start；分類的那顆已經不在了是跳過。
    #[tokio::test]
    async fn the_restart_path_follows_the_bot_kind() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let kid = crate::lifecycle::restart_kind_tests::live_child(&env, "ui").await;
        let since = env.herdr.methods().len();
        match restart_resuming(&app, &kid.id).await {
            Restarted::Busy(Skip::Child) => {}
            Restarted::Busy(w) => panic!("子 agent 必須以 child 跳過，不是 {}", w.code()),
            Restarted::Ok(_) => panic!("子 agent 不能被重啟"),
            Restarted::Failed(e) => panic!("子 agent 應該是跳過，不是失敗：{e:#}"),
        }
        assert_eq!(env.herdr.methods().len(), since, "子 agent 沒有任何 herdr 呼叫");
        crate::lifecycle::restart_kind_tests::assert_child_untouched(&env, &kid).await;
        assert!(db::bot(&app.db, &kid.id).await.unwrap().unwrap().deleted_at.is_none());
        assert!(env.herdr.tab(&kid.tab_id).unwrap().panes.contains(&kid.pane_id));

        let bot = crate::testing::claude_bot(&app, &env.project_id, "alfa").await;
        sqlx::query("UPDATE bots SET identity='nope-not-on-this-host' WHERE id=?").bind(&bot.id).execute(&app.db).await.unwrap();
        crate::testing::fake_run(&app, &bot.id).await;
        match restart_resuming(&app, &bot.id).await {
            Restarted::Failed(e) => assert!(format!("{e:#}").contains("identity is not known"), "{e:#}"),
            _ => panic!("一般 bot 走 stop + start，身份不存在時 start 失敗"),
        }
        assert!(matches!(restart_resuming(&app, "no-such-bot").await, Restarted::Busy(Skip::NoLongerPending)));
    }

    /// herdr 回 agent_name_taken（舊 agent 還掛在原 pane）：不能留成「沒有 active run」讓 reconcile 退役軟刪（2026-09-22）。
    #[tokio::test]
    async fn a_name_taken_restart_keeps_the_child_alive_with_a_running_run() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let kid = crate::lifecycle::restart_kind_tests::live_child(&env, "pvd").await;
        env.herdr.fail_next("agent.start", crate::testing::Fault::RefuseWith("agent_name_taken"));
        let err = lifecycle::restart_child_in_pane_with(&app, &kid.id, true).await.expect_err("名字被占，重啟沒成功");
        match err {
            lifecycle::LcError::Conflict(v) => assert_eq!(v["reason"], "agent_name_taken", "{v}"),
            other => panic!("{other:?}"),
        }
        let bot = db::bot(&app.db, &kid.id).await.unwrap().unwrap();
        assert!(bot.deleted_at.is_none(), "bot 不能被軟刪");
        let run = db::active_run(&app.db, &kid.id).await.unwrap().expect("要有 active run，reconcile 才不會把它當退役");
        assert_eq!(run.state, "running");
        assert!(env.herdr.tab(&kid.tab_id).unwrap().panes.contains(&kid.pane_id), "pane 沒被關");

        sqlx::query("UPDATE supervisor_notes SET body='2000-01-01T00:00:00.000Z' WHERE supervisor_id=? AND kind='child_retirement_grace'")
            .bind(&kid.id)
            .execute(&app.db)
            .await
            .unwrap();
        crate::runners::app_ports_p11::test_helpers::reconcile_host(&app, crate::config::LOCAL_HOST).await.unwrap();
        let bot = db::bot(&app.db, &kid.id).await.unwrap().unwrap();
        assert!(bot.deleted_at.is_none(), "reconcile must not retire a child after agent_name_taken");
        let reason: String = sqlx::query_scalar("SELECT body FROM supervisor_notes WHERE supervisor_id=? AND kind='child_retirement_hold' ORDER BY created_at DESC, rowid DESC LIMIT 1")
            .bind(&kid.id)
            .fetch_one(&app.db)
            .await
            .unwrap();
        assert!(reason.contains("agent_name_taken") && reason.contains("ownership is uncertain"), "persist the fail-closed reason: {reason}");
    }

    #[tokio::test]
    async fn spawn_reports_a_child_as_skipped() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let kid = crate::lifecycle::restart_kind_tests::live_child(&env, "rh").await;
        sqlx::query("UPDATE bots SET managed_by='user' WHERE id=?").bind(&kid.id).execute(&app.db).await.unwrap();
        mark_update_pending(&app, &kid.run_id).await;
        let mut events = app.subscribe();

        let result = spawn(&app).await.unwrap();
        assert_eq!(result["total"], 0);
        assert!(result["planned"].as_array().unwrap().is_empty());
        let skipped = result["skipped"].as_array().unwrap();
        assert_eq!(skipped.len(), 1, "{result}");
        assert_eq!(skipped[0]["bot_id"], kid.id);
        assert_eq!(skipped[0]["reason"], "child");
        assert!(skipped[0]["reason_label"].as_str().unwrap().contains("父 bot"));
        let done = events.try_recv().expect("empty batch emits done");
        assert_eq!(done.kind, "bots_restart_done");
        assert_eq!(done.data["skipped"][0]["bot_id"], kid.id);
        assert_eq!(done.data["skipped"][0]["reason"], "child");
    }

    /// 驗收四：批次裡一顆分類失敗不中斷整批——它與後面那顆各自列在 `failed`，子 agent 沒被動、也沒有被記成跳過。
    #[tokio::test]
    async fn one_unclassifiable_bot_does_not_stop_the_batch() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let kid = crate::lifecycle::restart_kind_tests::live_child(&env, "ui").await;
        mark_update_pending(&app, &kid.run_id).await;
        let other = db::ulid();
        sqlx::query(
            "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, identity, created_at)
             VALUES (?,?,'alfa','claude','[]',0,1,'tok','nope',?)",
        )
        .bind(&other)
        .bind(&env.project_id)
        .bind(db::now())
        .execute(&app.db)
        .await
        .unwrap();
        let other_run = crate::testing::fake_run(&app, &other).await;
        mark_update_pending(&app, &other_run).await;
        first_bot_read_fails(&app, &kid.id);
        let mut events = app.subscribe();

        run_batch(&app, "batch-lookup", vec![(kid.id.clone(), "ui".into()), (other.clone(), "alfa".into())], vec![], None).await;

        let mut done = None;
        while let Ok(ev) = events.try_recv() {
            if ev.kind == "bots_restart_done" {
                done = Some(ev.data);
            }
        }
        let done = done.expect("done 一定會送");
        let failed = done["failed"].as_array().unwrap();
        assert_eq!(failed.len(), 1, "{done}");
        assert_eq!(failed[0]["bot_id"], other.as_str(), "後面那顆照跑、照列");
        let skipped = done["skipped"].as_array().unwrap();
        assert_eq!(skipped.len(), 1, "{done}");
        assert_eq!(skipped[0]["bot_id"], kid.id.as_str());
        assert!(matches!(skipped[0]["reason"].as_str(), Some("state_unreadable" | "child")), "{done}");
        assert!(done["ok"].as_array().unwrap().is_empty(), "{done}");
        crate::lifecycle::restart_kind_tests::assert_child_untouched(&env, &kid).await;
        assert!(db::bot(&app.db, &kid.id).await.unwrap().unwrap().deleted_at.is_none());
    }

    /// 輪到它時 DB 讀不到它的狀態：是「這次沒動它」，不是「已經不用重啟」（那會讓人以為更新套上了）。
    #[tokio::test]
    async fn a_bot_whose_state_cannot_be_read_at_restart_time_is_skipped_as_unreadable() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let bot = crate::testing::claude_bot(&app, &env.project_id, "alfa").await;
        let run = crate::testing::fake_run(&app, &bot.id).await;
        mark_update_pending(&app, &run).await;
        assert_eq!(recheck(&app, &bot.id).await, None, "前提：讀得到時它還是候選、可以重啟");

        for table in ["runs", "bots", "turns"] {
            crate::testing::make_table_unreadable(&app, table).await;
            assert_eq!(recheck(&app, &bot.id).await, Some(Skip::StateUnreadable), "{table} 讀不到");
            crate::testing::make_table_readable(&app, table).await;
        }
        let mut events = app.subscribe();
        crate::testing::make_table_unreadable(&app, "runs").await;
        run_batch(&app, "batch-unreadable", vec![(bot.id.clone(), "alfa".into())], vec![], None).await;
        crate::testing::make_table_readable(&app, "runs").await;
        assert_eq!(db::active_run(&app.db, &bot.id).await.unwrap().map(|r| r.id), Some(run), "沒動它");
        let mut done = None;
        while let Ok(ev) = events.try_recv() {
            if ev.kind == "bots_restart_done" {
                done = Some(ev.data);
            }
        }
        let done = done.expect("done 一定會送");
        assert_eq!(done["skipped"][0]["reason"], "state_unreadable", "{done}");
        assert!(done["ok"].as_array().unwrap().is_empty() && done["failed"].as_array().unwrap().is_empty(), "{done}");
    }

    /// 讀不到誰是總管：不知道就排不出「總管最後重啟」，整批不開（沒動任何一顆），也不留著批次的名額。
    #[tokio::test]
    async fn a_batch_does_not_start_when_the_supervisor_cannot_be_identified() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let key = app.data_dir.display().to_string();
        crate::testing::make_table_unreadable(&app, "supervisors").await;
        assert!(spawn(&app).await.is_err(), "讀不到 supervisors：不能當成沒有總管");
        assert!(!running_batches().lock().unwrap().contains_key(&key), "沒開成的批次不佔著名額");
        crate::testing::make_table_readable(&app, "supervisors").await;
        assert_eq!(spawn(&app).await.unwrap()["total"], 0);
    }

    #[test]
    fn nothing_to_do_is_an_empty_plan() {
        let (go, skip) = plan(&[]);
        assert!(go.is_empty() && skip.is_empty());
    }

    /// #351：批次重啟替總管排的「60 秒內沒回來就再啟動一次」是延遲任務，等待期間使用者按了明確的停止
    /// （`desired_running=0` 是看門狗的權威意圖）不能被它拉回來。以前它到期直接 `start_bot_with`，不重讀意圖。
    async fn supervisor_fixture(env: &crate::testing::Env, name: &str) -> String {
        crate::runners::app_ports_p11::test_helpers::supervisor_store_get_or_init(&env.app.db).await.unwrap();
        let bot = crate::testing::claude_bot(&env.app, &env.project_id, name).await;
        sqlx::query("UPDATE supervisors SET bot_id=?, desired_running=1 WHERE id=?").bind(&bot.id).bind(crate::runners::app_ports_p11::test_helpers::SUPERVISOR_ID).execute(&env.app.db).await.unwrap();
        bot.id
    }

    fn starts(env: &crate::testing::Env) -> usize {
        env.herdr.methods().iter().filter(|m| *m == "agent.start").count()
    }

    #[tokio::test]
    async fn a_user_stop_during_the_wait_is_not_undone_by_the_verifier() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let bot = supervisor_fixture(&env, "agm-a").await;
        let verifier = tokio::spawn(verify_supervisor_back_with(app.clone(), bot.clone(), "agm-a".into(), "batch-1".into(), Duration::from_millis(400), Duration::from_millis(50)));
        tokio::time::sleep(Duration::from_millis(120)).await;
        crate::runners::app_ports_p11::test_helpers::supervisor_store_set_desired_running(&app.db, false).await.unwrap();
        verifier.await.unwrap();
        assert_eq!(starts(&env), 0, "使用者明確停掉之後，舊批次的驗證任務不能把它拉回來");
        assert!(db::active_run(&app.db, &bot).await.unwrap().is_none());
    }

    /// 等待期間總管被重新設定成別顆 bot：舊的驗證任務不能動已經不是總管的那顆。
    #[tokio::test]
    async fn a_verifier_for_a_bot_that_is_no_longer_the_supervisor_does_nothing() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let bot = supervisor_fixture(&env, "agm-b").await;
        let other = crate::testing::claude_bot(&app, &env.project_id, "agm-other").await;
        let verifier = tokio::spawn(verify_supervisor_back_with(app.clone(), bot.clone(), "agm-b".into(), "batch-2".into(), Duration::from_millis(400), Duration::from_millis(50)));
        tokio::time::sleep(Duration::from_millis(120)).await;
        sqlx::query("UPDATE supervisors SET bot_id=? WHERE id=?").bind(&other.id).bind(crate::runners::app_ports_p11::test_helpers::SUPERVISOR_ID).execute(&app.db).await.unwrap();
        verifier.await.unwrap();
        assert_eq!(starts(&env), 0, "已經不是總管的 bot 不能被舊批次的驗證任務啟動");
    }

    /// 意圖沒變（仍要它跑）而它沒回來：照舊補啟動一次。
    #[tokio::test]
    async fn an_unchanged_intent_still_gets_its_one_retry() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let bot = supervisor_fixture(&env, "agm-c").await;
        verify_supervisor_back_with(app.clone(), bot.clone(), "agm-c".into(), "batch-3".into(), Duration::from_millis(200), Duration::from_millis(50)).await;
        assert_eq!(starts(&env), 1, "意圖沒變、沒回來：補啟動一次");
    }

    /// #566 夾具：一顆帶著更新通知、閒置的 bot（身份是這台不認得的，重啟在 start 那一步就被擋下、不真的開 pane）。
    async fn pending_bot(env: &crate::testing::Env, name: &str, kind: &str, notice: &str) -> (String, String) {
        let b = crate::testing::claude_bot(&env.app, &env.project_id, name).await;
        sqlx::query("UPDATE bots SET kind=?, identity='nope' WHERE id=?").bind(kind).bind(&b.id).execute(&env.app.db).await.unwrap();
        let run = crate::testing::fake_run(&env.app, &b.id).await;
        sqlx::query("UPDATE runs SET update_notice=? WHERE id=?").bind(notice).bind(&run).execute(&env.app.db).await.unwrap();
        (b.id, run)
    }

    /// 把批次事件收進一份清單，測試用 `eventually!` 看。
    fn collect_restart_events(app: &Arc<App>) -> Arc<std::sync::Mutex<Vec<(String, serde_json::Value)>>> {
        let seen = Arc::new(std::sync::Mutex::new(Vec::new()));
        let (mut rx, out) = (app.subscribe(), seen.clone());
        tokio::spawn(async move {
            while let Ok(ev) = rx.recv().await {
                if ev.kind.starts_with("bots_restart_") {
                    out.lock().unwrap().push((ev.kind.to_string(), ev.data));
                }
            }
        });
        seen
    }

    /// 把第一批卡在「輪到 `bot_id`、還沒開始重啟」那一刻，放行之前它一直佔著同時只准一批的那一格。
    fn hold_batch_at(bot_id: &str) -> tokio::sync::oneshot::Sender<()> {
        let (release, gate) = tokio::sync::oneshot::channel::<()>();
        crate::race_point::arm("bulk_restart_before_lookup", bot_id, move || async move {
            gate.await.ok();
        });
        release
    }

    /// #566：一批不相干的（claude 全域）重啟正在跑、清單早就定了，這時 codex 在 local 裝好、開那台 codex 的範圍批次。
    /// 以前拿到那一批的 `already_running`（total 0、沒排任何 codex），cli-update 照樣報成功，那批跑完 codex 還是舊版。
    /// 現在要回 `deferred`，而且那批一放掉，這台的 codex 自己接著跑一批，不用再按一次。
    #[tokio::test]
    async fn a_scoped_restart_behind_an_unrelated_batch_is_deferred_and_runs_after_it() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let (cl, _) = pending_bot(&env, "cl", "claude", "Update installed · Restart to update").await;
        let (cx, cx_run) = pending_bot(&env, "cx", "codex", "codex 有新版 0.157.0（這個 run 跑的是 0.155.1），需安裝").await;
        let events = collect_restart_events(&app);
        let release = hold_batch_at(&cl);

        let first = spawn(&app).await.unwrap();
        assert_eq!(first["planned"].as_array().unwrap().len(), 1, "第一批只有 claude：{first}");
        sqlx::query("UPDATE runs SET update_notice='codex 有新版 0.157.0（這個 run 跑的是 0.155.1），已安裝，重啟套用' WHERE id=?")
            .bind(&cx_run)
            .execute(&app.db)
            .await
            .unwrap();
        let scoped = spawn_scoped(&app, Some(&Scope { kind: "codex".into(), host: "local".into() })).await.unwrap();

        assert_eq!(scoped["restart_status"], "deferred", "不相干的那一批沒有涵蓋 codex，不能當成已經交出去：{scoped}");
        assert_eq!(scoped["behind_batch_id"], first["batch_id"], "{scoped}");
        assert_ne!(scoped["batch_id"], first["batch_id"], "不能把 codex 的進度掛到那一批上：{scoped}");
        let touched_cx = |evs: &[(String, serde_json::Value)]| evs.iter().any(|(k, d)| k == "bots_restart_progress" && d["bot_id"] == cx);
        assert!(!touched_cx(&events.lock().unwrap()), "放行之前 codex 不能動");

        release.send(()).unwrap();
        assert!(
            crate::testing::eventually!(events.lock().unwrap().iter().any(|(k, d)| k == "bots_restart_progress"
                && d["bot_id"] == cx
                && d["batch_id"] != first["batch_id"])),
            "那批放掉之後，這台的 codex 要自己接著跑一批：{:?}",
            events.lock().unwrap()
        );
        let first_done = events.lock().unwrap().iter().find(|(k, d)| k == "bots_restart_done" && d["batch_id"] == first["batch_id"]).cloned();
        let first_done = first_done.expect("第一批照常收尾").1;
        assert!(!first_done["ok"].to_string().contains(&cx) && !first_done["failed"].to_string().contains(&cx), "第一批沒有動 codex：{first_done}");
    }

    /// #566 反向：正在跑的那一批**真的**還排著這台的 codex（它定清單時 codex 已經裝好）——這時不用再開一批，
    /// 回 `already_covered` 指向那一批，而且 codex 只被那一批動一次。
    #[tokio::test]
    async fn a_scoped_restart_already_in_the_running_batch_is_covered_once() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let (cl, _) = pending_bot(&env, "cl", "claude", "Update installed · Restart to update").await;
        let (cx, _) = pending_bot(&env, "cx", "codex", "codex 有新版 0.157.0（這個 run 跑的是 0.155.1），已安裝，重啟套用").await;
        let events = collect_restart_events(&app);
        let release = hold_batch_at(&cl);

        let first = spawn(&app).await.unwrap();
        assert_eq!(first["planned"].as_array().unwrap().len(), 2, "{first}");
        assert_eq!(first["planned"][1]["bot_id"], cx, "codex 排在 claude 後面，第一批卡在 claude 時它還沒輪到：{first}");
        let scoped = spawn_scoped(&app, Some(&Scope { kind: "codex".into(), host: "local".into() })).await.unwrap();

        assert_eq!(scoped["restart_status"], "already_covered", "{scoped}");
        assert_eq!(scoped["batch_id"], first["batch_id"], "{scoped}");

        release.send(()).unwrap();
        assert!(crate::testing::eventually!(events.lock().unwrap().iter().any(|(k, d)| k == "bots_restart_done" && d["batch_id"] == first["batch_id"])));
        tokio::time::sleep(Duration::from_millis(300)).await;
        let evs = events.lock().unwrap().clone();
        let restarting_cx = evs.iter().filter(|(k, d)| k == "bots_restart_progress" && d["bot_id"] == cx && d["status"] == "restarting").count();
        assert_eq!(restarting_cx, 1, "codex 只被那一批動一次：{evs:?}");
        assert!(evs.iter().all(|(_, d)| d["batch_id"] == first["batch_id"]), "不能再多開一批：{evs:?}");
    }

    /// 使用者按 ⌃⌃（不限範圍）時，正在跑的是 cli-update 開的**範圍批次**（只有那台的 codex）：以前拿到那一批的
    /// `already_running`（total 0、不帶 `restart_status`），前端說「進度照那一批顯示」，可是等著套用的 claude 根本不在那一批裡，
    /// 跑完還是舊版、也沒有人接著做。現在要說清楚排在那批後面（`deferred`），放掉那一格時自己接著開一批全域的。
    #[tokio::test]
    async fn an_unscoped_restart_behind_a_scoped_batch_is_deferred_and_runs_after_it() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let (cl, _) = pending_bot(&env, "cl", "claude", "Update installed · Restart to update").await;
        let (cx, _) = pending_bot(&env, "cx", "codex", "codex 有新版 0.157.0（這個 run 跑的是 0.155.1），已安裝，重啟套用").await;
        let events = collect_restart_events(&app);
        let release = hold_batch_at(&cx);

        let scoped = spawn_scoped(&app, Some(&Scope { kind: "codex".into(), host: "local".into() })).await.unwrap();
        assert_eq!(scoped["planned"].as_array().unwrap().len(), 1, "範圍批次只有 codex：{scoped}");
        let all = spawn(&app).await.unwrap();

        assert_eq!(all["restart_status"], "deferred", "那一批沒有涵蓋 claude，不能說成接回去看進度：{all}");
        assert_eq!(all["behind_batch_id"], scoped["batch_id"], "{all}");
        let touched_cl = |evs: &[(String, serde_json::Value)]| evs.iter().any(|(k, d)| k == "bots_restart_progress" && d["bot_id"] == cl);
        assert!(!touched_cl(&events.lock().unwrap()), "放行之前 claude 不能動");

        release.send(()).unwrap();
        assert!(
            crate::testing::eventually!(events.lock().unwrap().iter().any(|(k, d)| k == "bots_restart_progress"
                && d["bot_id"] == cl
                && d["batch_id"] != scoped["batch_id"])),
            "範圍批次放掉之後，等著的 claude 要自己接著跑一批：{:?}",
            events.lock().unwrap()
        );
    }

    /// 反向：正在跑的範圍批次**已經涵蓋**全部等著的 bot——不限範圍再按一次照舊只是接回那一批，不另排一批。
    #[tokio::test]
    async fn an_unscoped_restart_fully_covered_by_the_scoped_batch_just_joins_it() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let (cx, cx_run) = pending_bot(&env, "cx", "codex", "codex 有新版 0.157.0（這個 run 跑的是 0.155.1），已安裝，重啟套用").await;
        let (cx2, _) = pending_bot(&env, "cx2", "codex", "codex 有新版 0.157.0（這個 run 跑的是 0.155.1），已安裝，重啟套用").await;
        let events = collect_restart_events(&app);
        let release = hold_batch_at(&cx);

        let scoped = spawn_scoped(&app, Some(&Scope { kind: "codex".into(), host: "local".into() })).await.unwrap();
        assert!(scoped["planned"].as_array().unwrap().iter().any(|p| p["bot_id"] == cx2), "{scoped}");
        assert!(
            crate::testing::eventually!(events.lock().unwrap().iter().any(|(k, d)| k == "bots_restart_progress" && d["bot_id"] == cx && d["status"] == "restarting")),
            "{:?}",
            events.lock().unwrap()
        );
        sqlx::query("UPDATE runs SET update_notice=NULL WHERE id=?").bind(&cx_run).execute(&app.db).await.unwrap();
        let all = spawn(&app).await.unwrap();
        assert_eq!(all["already_running"], true, "{all}");
        assert_eq!(all["batch_id"], scoped["batch_id"], "{all}");
        assert!(all.get("restart_status").is_none() || all["restart_status"] == "already_covered", "{all}");

        release.send(()).unwrap();
        assert!(crate::testing::eventually!(events.lock().unwrap().iter().any(|(k, d)| k == "bots_restart_done" && d["batch_id"] == scoped["batch_id"])));
        tokio::time::sleep(Duration::from_millis(300)).await;
        assert!(events.lock().unwrap().iter().all(|(_, d)| d["batch_id"] == scoped["batch_id"]), "不能多開一批：{:?}", events.lock().unwrap());
    }

    /// #566：清單裡有這顆、但已經輪到它（正在重啟或已經動過）就不算「還排著」——那一次重啟不保證吃到剛裝好的新版，
    /// 要排成後續、到時重新挑（真的換好了就不再是候選，不會重啟兩次）。
    #[tokio::test]
    async fn a_target_the_running_batch_already_reached_does_not_count_as_covered() {
        let env = crate::testing::env().await;
        let app = env.app.clone();
        let (cx, _) = pending_bot(&env, "cx", "codex", "codex 有新版 0.157.0（這個 run 跑的是 0.155.1），已安裝，重啟套用").await;
        let events = collect_restart_events(&app);
        let release = hold_batch_at(&cx);

        let first = spawn(&app).await.unwrap();
        assert!(crate::testing::eventually!(events.lock().unwrap().iter().any(|(k, d)| k == "bots_restart_progress" && d["bot_id"] == cx)), "第一批要先輪到 codex");
        let scoped = spawn_scoped(&app, Some(&Scope { kind: "codex".into(), host: "local".into() })).await.unwrap();

        assert_eq!(scoped["restart_status"], "deferred", "{scoped}");
        assert_eq!(scoped["behind_batch_id"], first["batch_id"], "{scoped}");
        release.send(()).unwrap();
        assert!(crate::testing::eventually!(running_batch(&app.data_dir).is_none()), "後續重新挑、沒得重啟就收掉");
    }
}
