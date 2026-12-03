use super::super::{LcError, LcHost, LcResult, RunClient, agy_busy, client_for_run, dead_panes, db, screen, up};
use super::observed_status::{self, ClaudeIdleEvidence, claude_idle_evidence};
use crate::composer_parse::{BoxState, box_state};
use crate::herdr::{AgentStatus, PaneRead};
use serde::Serialize;
use serde_json::json;
use std::collections::HashSet;
use std::sync::{Mutex, OnceLock};
use std::time::Duration;

const SAMPLE_GAP: Duration = Duration::from_millis(1250);
const READ_DEADLINE: Duration = Duration::from_secs(20);

#[derive(Serialize, Clone, Copy, Debug, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
pub enum Outcome {
    Blocked,
    Working,
    Background,
    Idle,
    Draft,
    Unreadable,
    PaneGone,
    TurnOpen,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Finding {
    pub outcome: Outcome,
    pub reason: &'static str,
}

fn found(outcome: Outcome, reason: &'static str) -> Finding {
    Finding { outcome, reason }
}

#[derive(Debug)]
pub struct Observed {
    pub finding: Finding,
    pub background_jobs: u32,
    pub screen_summary: Option<Vec<String>>,
}

impl From<Finding> for Observed {
    fn from(finding: Finding) -> Self {
        Self { finding, background_jobs: 0, screen_summary: None }
    }
}

struct Sample {
    screen: PaneRead,
    status: Option<AgentStatus>,
    agy_live: Option<agy_busy::LiveState>,
}

impl Sample {
    fn same_as(&self, other: &Self) -> bool {
        self.screen.text == other.screen.text
            && self.screen.revision == other.screen.revision
            && self.screen.format == other.screen.format
            && self.status == other.status
            && self.agy_live == other.agy_live
    }
}

enum Observation {
    Read(Sample),
    PaneGone,
    Unreadable(&'static str),
}

struct Context<'a> {
    run_id: &'a str,
    kind: &'a str,
    turn: Option<&'a str>,
    known_jobs: Option<u32>,
    background: u32,
    /// agy：進行中回合的背景工作證據還在（記憶體或資料庫，唯讀）。
    agy_held: bool,
}

fn diagnose(cx: &Context<'_>, first: &Sample, last: &Sample, plain: &str) -> Finding {
    use Outcome::{Background, Blocked, Draft, Idle, TurnOpen, Unreadable, Working};
    let kind = cx.kind;
    let composer = box_state(kind, &last.screen.text);
    if observed_status::menu(plain)
        || (!plain.trim().is_empty() && crate::tui_prompts::screen_has_answerable_prompt(plain))
        || crate::tui_prompts::stuck_at_login(plain)
        || (kind == "agy"
            && (crate::agy_screen::blocking_dialog(plain).is_some()
                || crate::agy_screen::shortcuts_help_open(plain)
                || crate::agy_screen::feedback_survey_open(plain)))
    {
        return found(Blocked, "answerable_prompt");
    }
    if !first.same_as(last) {
        return found(Working, "activity_changed");
    }
    let claude = (kind == "claude").then(|| claude_idle_evidence(cx.run_id, Some(plain), cx.known_jobs));
    if (kind != "agy" && super::pane_still_busy(plain))
        || am_base::compacting::since_at(cx.run_id, chrono::Utc::now()).is_some()
        || am_base::compacting::screen_shows(plain)
    {
        return found(Working, "foreground_activity");
    }
    if let Some(live) = &last.agy_live {
        if live.tool_confirmation_pending || live.pending_input_count > 0 {
            return found(Working, "pending_input");
        }
        if live.task_count == 0 && !live.is_fully_idle() {
            return found(Working, "foreground_activity");
        }
    }
    if cx.background > 0 && composer != BoxState::Unready {
        return found(Background, "background_work");
    }
    if claude == Some(ClaudeIdleEvidence::Working)
        || (kind == "agy"
            && (crate::agy_screen::is_busy(plain) || cx.agy_held))
        || (cx.turn.is_some()
            && screen::extract_reply(kind, plain).as_deref().is_some_and(super::is_tool_progress))
    {
        return found(Working, "foreground_activity");
    }
    match composer {
        BoxState::NonEmpty => return found(Draft, "unsent_draft"),
        BoxState::Unready => return found(Unreadable, "missing_composer"),
        BoxState::Empty => {}
    }
    if cx.turn.is_some() {
        return found(TurnOpen, "turn_unconfirmed");
    }
    let agrees = last.status == Some(AgentStatus::Idle)
        || (last.status == Some(AgentStatus::Working) && claude == Some(ClaudeIdleEvidence::Idle));
    if !agrees || claude == Some(ClaudeIdleEvidence::Unknown) {
        return found(Working, "status_unconfirmed");
    }
    found(Idle, "empty_composer")
}

pub fn target_changed() -> LcError {
    LcError::conflict("recheck_target_changed", json!({}))
}

pub fn host_unavailable() -> LcError {
    LcError::Unavailable(json!({"error":"recheck_host_unavailable", "retryable":true}))
}

async fn sample(client: &RunClient, run: &db::Run, pane: &str) -> anyhow::Result<Observation> {
    let Some(info) = client.pane_get(pane).await? else {
        return Ok(Observation::PaneGone);
    };
    let agent = client.agent_get(pane).await?;
    let matches = agent.as_ref().is_some_and(|agent| {
        let session = dead_panes::herdr_session_id(agent);
        let terminal_matches = run
            .terminal_id
            .as_ref()
            .is_some_and(|id| agent.terminal_id.as_ref() == Some(id));
        let session_matches = run
            .native_session_id
            .as_ref()
            .is_some_and(|id| session.as_ref() == Some(id));
        agent.pane_id == pane
            && if run.terminal_id.is_some() {
                terminal_matches
                    && (run.native_session_id.is_none() || session.is_none() || session_matches)
            } else {
                session_matches
            }
    });
    if !matches || info.pane_id != pane {
        return Ok(Observation::Unreadable("pane_identity_unconfirmed"));
    }
    let screen = crate::composer_parse::read_styled_snapshot(client, pane, "visible", 200).await?;
    if screen.pane_id != pane
        || screen.source != "visible"
        || screen.truncated
        || !matches!(screen.format.as_str(), "ansi" | "text")
    {
        return Ok(Observation::Unreadable("incomplete_screen"));
    }
    Ok(Observation::Read(Sample {
        screen,
        status: info.agent_status.map(AgentStatus::normalized),
        agy_live: agy_busy::live_state(&run.id),
    }))
}

fn tail_summary(text: &str) -> Vec<String> {
    let text = crate::composer_parse::strip_ansi(text);
    let mut rows: Vec<_> = text
        .lines()
        .rev()
        .filter(|line| !line.trim().is_empty())
        .take(5)
        .map(|row| row.chars().filter(|c| !c.is_control()).take(160).collect())
        .collect();
    rows.reverse();
    rows
}

fn background_count(
    app: &(impl crate::background_jobs::JobCounts + crate::background_hook::HookSnapshots),
    run_id: &str,
) -> u32 {
    let observed = crate::background_jobs::known(app, run_id).unwrap_or(0);
    let hook_jobs = app
        .background_hook()
        .lock()
        .unwrap_or_else(|e| e.into_inner())
        .get(run_id)
        .map_or(0, |snapshot| snapshot.jobs());
    observed.max(hook_jobs)
}

pub async fn hook_pending(pool: &sqlx::SqlitePool, bot_id: &str) -> Result<bool, sqlx::Error> {
    sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM hook_events WHERE bot_id=? AND processed_at IS NULL)")
        .bind(bot_id)
        .fetch_one(pool)
        .await
}

async fn last_hook(pool: &sqlx::SqlitePool, bot_id: &str) -> Result<Option<(i64, String)>, sqlx::Error> {
    sqlx::query_as("SELECT rowid,id FROM hook_events WHERE bot_id=? ORDER BY rowid DESC LIMIT 1")
        .bind(bot_id)
        .fetch_optional(pool)
        .await
}

pub fn observe<'a>(
    app: &'a (impl LcHost + crate::background_hook::HookSnapshots),
    bot: &'a db::Bot,
    run: &'a db::Run,
) -> impl std::future::Future<Output = LcResult<Observed>> + Send + 'a {
    Box::pin(observe_inner(app, bot, run))
}

async fn observe_inner(
    app: &(impl LcHost + crate::background_hook::HookSnapshots),
    bot: &db::Bot,
    run: &db::Run,
) -> LcResult<Observed> {
    let Some(pane) = run.pane_id.as_deref().filter(|pane| !pane.is_empty()) else {
        return Ok(found(Outcome::PaneGone, "pane_gone").into());
    };
    let turn = db::in_flight_turn(app.db(), &run.id).await.map_err(up)?;
    let hook = last_hook(app.db(), &bot.id).await.map_err(up)?;
    let (client, first, last) = tokio::time::timeout(READ_DEADLINE, async {
        let client = client_for_run(app, run).await.map_err(|e| match e {
            LcError::Conflict(_) | LcError::Forbidden(_) => e,
            _ => host_unavailable(),
        })?;
        let first = sample(&client, run, pane).await.map_err(|_| host_unavailable())?;
        #[cfg(feature = "test-hooks")]
        super::super::race_point::hit("recheck_after_first_sample", &run.id).await;
        tokio::time::sleep(crate::lifecycle::pane_settle(SAMPLE_GAP)).await;
        let last = sample(&client, run, pane).await.map_err(|_| host_unavailable())?;
        Ok::<_, LcError>((client, first, last))
    })
    .await
    .map_err(|_| host_unavailable())??;
    let fresh = db::run(app.db(), &run.id).await.map_err(up)?;
    if !client.fence.is_current_now()
        || !fresh.is_some_and(|r| r.state == "running" && r.pane_id == run.pane_id && r.terminal_id == run.terminal_id)
    {
        return Err(target_changed());
    }
    if hook_pending(app.db(), &bot.id).await.map_err(up)? || last_hook(app.db(), &bot.id).await.map_err(up)? != hook {
        return Ok(found(Outcome::Working, "hook_activity").into());
    }
    let (first, last) = match (first, last) {
        (Observation::Read(first), Observation::Read(last)) => (first, last),
        (Observation::PaneGone, Observation::PaneGone) => return Ok(found(Outcome::PaneGone, "pane_gone").into()),
        (Observation::Unreadable(reason), _) | (_, Observation::Unreadable(reason)) => {
            return Ok(found(Outcome::Unreadable, reason).into());
        }
        _ => return Ok(found(Outcome::Working, "activity_changed").into()),
    };
    let plain = crate::composer_parse::strip_ansi(&last.screen.text);
    let background = crate::background_jobs::parse(&bot.kind, &plain)
        .max(background_count(app, &run.id))
        .max(last.agy_live.as_ref().map_or(0, |live| live.task_count));
    let agy_held = match turn.as_ref() {
        Some(t) if bot.kind == "agy" => agy_busy::is_held_stored(app.db(), run, &t.id).await.map_err(up)?,
        _ => false,
    };
    let cx = Context {
        run_id: &run.id,
        kind: &bot.kind,
        turn: turn.as_ref().map(|t| t.id.as_str()),
        known_jobs: crate::background_jobs::known(app, &run.id),
        background,
        agy_held,
    };
    let finding = diagnose(&cx, &first, &last, &plain);
    Ok(Observed {
        finding,
        background_jobs: if finding.outcome == Outcome::Background { background } else { 0 },
        screen_summary: (finding.reason == "missing_composer").then(|| tail_summary(&plain)),
    })
}

fn composer_warnings() -> &'static Mutex<HashSet<String>> {
    static WARNINGS: OnceLock<Mutex<HashSet<String>>> = OnceLock::new();
    WARNINGS.get_or_init(Default::default)
}

pub fn composer_warning(run_id: &str) -> bool {
    composer_warnings()
        .lock()
        .unwrap_or_else(|e| e.into_inner())
        .contains(run_id)
}

pub(in crate::lifecycle) fn mark_composer_warning(run_id: &str) -> bool {
    composer_warnings()
        .lock()
        .unwrap_or_else(|e| e.into_inner())
        .insert(run_id.to_string())
}

pub fn clear_composer_warning(run_id: &str) -> bool {
    composer_warnings()
        .lock()
        .unwrap_or_else(|e| e.into_inner())
        .remove(run_id)
}

pub async fn clear_composer_warning_after_delivery(
    app: &(impl crate::capabilities::Db + crate::capabilities::BotStatusEmit),
    turn_id: &str,
) {
    if composer_warnings()
        .lock()
        .unwrap_or_else(|e| e.into_inner())
        .is_empty()
    {
        return;
    }
    let run = sqlx::query_as::<_, (String, String)>(
        "SELECT r.id,r.bot_id FROM turns t JOIN runs r ON r.id=t.run_id WHERE t.id=?",
    )
    .bind(turn_id)
    .fetch_optional(app.db())
    .await;
    if let Ok(Some((run_id, bot_id))) = run {
        if clear_composer_warning(&run_id) {
            app.emit_bot_status(&bot_id).await;
        }
    }
}

pub(crate) fn retain_composer_warnings(active: &[String]) {
    composer_warnings()
        .lock()
        .unwrap_or_else(|e| e.into_inner())
        .retain(|id| active.contains(id));
}
