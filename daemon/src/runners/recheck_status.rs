use crate::capabilities::{BotStatusEmit, HerdrRoutes};
use crate::config::LOCAL_HOST;
use crate::db;
use crate::events::DRAIN_BUDGET;
use crate::lifecycle::poller::recheck_status::{self as observe, Finding, Observed, Outcome};
use crate::lifecycle::{poller, queue, LcError, LcResult};
use crate::state::App;
use serde::Serialize;
use serde_json::json;
use std::collections::HashSet;
use std::sync::{Arc, Mutex, OnceLock};
use std::time::Duration;

const HOOK_WAIT: Duration = if cfg!(test) { Duration::from_secs(1) } else { Duration::from_secs(5) };
const RECONCILE_WAIT: Duration = Duration::from_secs(10);
const FALLBACK_WAIT: Duration = Duration::from_secs(8);
const LOCK_WAIT: Duration = Duration::from_secs(5);
const TICK: Duration = Duration::from_millis(100);

#[derive(Serialize)]
struct Changes {
    status: bool,
    turn: bool,
    composer_warning: bool,
}

#[derive(Serialize)]
struct Status {
    state: String,
    agent_status: String,
}

impl From<&db::Run> for Status {
    fn from(run: &db::Run) -> Self {
        Self { state: run.state.clone(), agent_status: run.agent_status.clone() }
    }
}

#[derive(Serialize)]
pub struct Recheck {
    run_id: String,
    outcome: Outcome,
    reason: &'static str,
    turn_id: Option<String>,
    changed: Changes,
    before: Status,
    after: Status,
    queued_scheduled: bool,
    background_jobs: u32,
    background_secs: Option<i64>,
    background_stuck: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    screen_summary: Option<Vec<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    suggest: Option<&'static str>,
}

fn checking() -> &'static Mutex<HashSet<String>> {
    static CHECKING: OnceLock<Mutex<HashSet<String>>> = OnceLock::new();
    CHECKING.get_or_init(Default::default)
}

struct Claim(String);

impl Claim {
    fn take(bot_id: &str) -> Option<Self> {
        checking().lock().unwrap_or_else(|e| e.into_inner()).insert(bot_id.to_string()).then(|| Self(bot_id.to_string()))
    }
}

impl Drop for Claim {
    fn drop(&mut self) {
        checking().lock().unwrap_or_else(|e| e.into_inner()).remove(&self.0);
    }
}

fn busy() -> LcError {
    LcError::conflict("recheck_busy", json!({"retryable":true}))
}

fn up(e: impl std::fmt::Display) -> LcError {
    LcError::Upstream(e.to_string())
}

pub async fn recheck(app: &Arc<App>, bot_id: &str) -> LcResult<Recheck> {
    let bot = db::bot(&app.db, bot_id).await.map_err(up)?.filter(|b| b.deleted_at.is_none())
        .ok_or_else(|| LcError::NotFound("bot".into()))?;
    if crate::config::is_api_kind(&bot.kind) {
        return Err(LcError::Unprocessable(json!({"error":"recheck_requires_terminal"})));
    }
    crate::handoff::refuse(&app.db, bot_id).await?;
    let run = db::active_run(&app.db, bot_id).await.map_err(up)?
        .ok_or_else(|| LcError::conflict("no_active_run", json!({})))?;
    if run.state != "running" {
        return Err(LcError::conflict("run_not_running", json!({"state":run.state})));
    }
    let claim = Claim::take(bot_id).ok_or_else(busy)?;
    if app.bot_lock(bot_id).await.try_lock().is_err() {
        return Err(busy());
    }
    let app = app.clone();
    tokio::spawn(Box::pin(async move {
        let _claim = claim;
        recheck_claimed(&app, bot, run).await
    }))
    .await
    .map_err(up)?
}

async fn recheck_claimed(app: &Arc<App>, bot: db::Bot, before: db::Run) -> LcResult<Recheck> {
    let turn = db::in_flight_turn(&app.db, &before.id).await.map_err(up)?.map(|t| t.id);
    let host = db::bot_host(&app.db, &bot.id).await.map_err(up)?;
    if host != LOCAL_HOST {
        if !app.host_connected(&host).await {
            return Err(observe::host_unavailable());
        }
        match tokio::time::timeout(DRAIN_BUDGET, super::hookrecv::drain_remote_coalesced(app, &host, &bot.id)).await {
            Ok(Ok(_)) => {}
            _ => return Err(observe::host_unavailable()),
        }
    }
    let observed = if hooks_settled(app, &bot.id).await? {
        Box::pin(run_usual_flows(app, &host, &before)).await;
        None
    } else {
        Some(Observed::from(Finding { outcome: Outcome::Working, reason: "hook_activity" }))
    };
    report(app, &bot, before, turn, observed).await
}

async fn hooks_settled(app: &Arc<App>, bot_id: &str) -> LcResult<bool> {
    let deadline = tokio::time::Instant::now() + HOOK_WAIT;
    while observe::hook_pending(&app.db, bot_id).await.map_err(up)? {
        if tokio::time::Instant::now() >= deadline {
            return Ok(false);
        }
        app.hook_inbox_wake.notify_one();
        tokio::time::sleep(TICK).await;
    }
    Ok(true)
}

async fn run_usual_flows(app: &Arc<App>, host: &str, run: &db::Run) {
    resync(app, host, &run.id).await;
    let (app2, host2) = (app.clone(), host.to_string());
    let pass = tokio::spawn(Box::pin(async move { super::reconcile::reconcile_host_throttled(&app2, &host2).await }));
    match tokio::time::timeout(RECONCILE_WAIT, pass).await {
        Ok(Ok(Ok(_))) => {}
        Ok(Ok(Err(e))) => tracing::warn!(host, error = ?e, "recheck: reconcile pass failed"),
        Ok(Err(e)) => tracing::warn!(host, error = ?e, "recheck: reconcile pass panicked"),
        Err(_) => tracing::info!(host, "recheck: reconcile pass is still running"),
    }
    resync(app, host, &run.id).await;
    let Ok(Some(run)) = db::run(&app.db, &run.id).await else { return };
    if run.state != "running" {
        return;
    }
    let _ = match run.agent_status.as_str() {
        "working" => poller::settle_stale_working(app, &run).await,
        "blocked" => poller::settle_false_blocked(app, &run).await,
        _ => poller::reblock_if_prompt(app, &run).await,
    };
    let Ok(Some(turn)) = db::in_flight_turn(&app.db, &run.id).await else { return };
    if turn.delivery == "ok" && !app.progress_pollers.lock().await.contains_key(&run.id) {
        crate::lifecycle::arm_progress(app, &run.id, &run.bot_id, &turn.id).await;
    }
    let deadline = tokio::time::Instant::now() + FALLBACK_WAIT;
    while tokio::time::Instant::now() < deadline
        && app.fallback_timers.lock().await.contains_key(&run.id)
        && matches!(db::in_flight_turn(&app.db, &run.id).await, Ok(Some(now)) if now.id == turn.id)
    {
        tokio::time::sleep(TICK).await;
    }
}

async fn resync(app: &Arc<App>, host: &str, run_id: &str) {
    let Ok(Some(run)) = db::run(&app.db, run_id).await else { return };
    let Some(pane) = run.pane_id.as_deref().filter(|p| !p.is_empty() && run.state == "running") else { return };
    let session = match run.herdr_session.clone() {
        Some(session) => session,
        None => app.session_for_host(host).await.unwrap_or_default(),
    };
    let Some(client) = app.herdr_for_session(host, &session).await else { return };
    super::events::resync_pane_status(app, &client, host, &session, pane).await;
}

async fn report(
    app: &Arc<App>,
    bot: &db::Bot,
    before: db::Run,
    turn_before: Option<String>,
    observed: Option<Observed>,
) -> LcResult<Recheck> {
    let lock = app.bot_lock(&bot.id).await;
    let guard = tokio::time::timeout(LOCK_WAIT, lock.lock()).await.map_err(|_| busy())?;
    let run = db::run(&app.db, &before.id).await.map_err(up)?.ok_or_else(observe::target_changed)?;
    if db::active_run(&app.db, &bot.id).await.map_err(up)?.is_some_and(|active| active.id != run.id) {
        return Err(observe::target_changed());
    }
    let observed = match observed {
        Some(observed) => observed,
        None if run.state != "running" => Finding { outcome: Outcome::PaneGone, reason: "pane_gone" }.into(),
        None => observe::observe(app, bot, &run).await?,
    };
    let after = db::run(&app.db, &run.id).await.map_err(up)?.ok_or_else(observe::target_changed)?;
    let turn = db::in_flight_turn(&app.db, &run.id).await.map_err(up)?.map(|t| t.id);
    let Finding { mut outcome, mut reason } = observed.finding;
    if outcome == Outcome::Idle && (after.agent_status != "idle" || turn.is_some()) {
        (outcome, reason) = (Outcome::Working, "status_unconfirmed");
    }
    let mut queued_scheduled = false;
    let mut composer_warning = false;
    if outcome == Outcome::Idle {
        composer_warning = observe::clear_composer_warning(&run.id);
        queued_scheduled = sqlx::query_scalar(
            "SELECT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.status='queued')",
        ).bind(&bot.id).fetch_one(&app.db).await.map_err(up)?;
        queue::schedule_flush_queued(app, &bot.id);
    }
    drop(guard);
    if composer_warning {
        app.emit_bot_status(&bot.id).await;
    }
    let duration = (outcome == Outcome::Background)
        .then(|| crate::background_jobs::duration(app, &run.id).unwrap_or((0, 0, false)));
    let restart = after.state == "running" && (outcome == Outcome::PaneGone || reason == "missing_composer");
    Ok(Recheck {
        run_id: run.id,
        outcome,
        reason,
        changed: Changes {
            status: before.state != after.state || before.agent_status != after.agent_status,
            turn: turn_before.is_some() && turn != turn_before,
            composer_warning,
        },
        turn_id: turn,
        before: (&before).into(),
        after: (&after).into(),
        queued_scheduled,
        background_jobs: observed.background_jobs,
        background_secs: duration.map(|(_, secs, _)| secs),
        background_stuck: duration.is_some_and(|(_, _, stuck)| stuck),
        screen_summary: observed.screen_summary,
        suggest: restart.then_some("restart"),
    })
}
