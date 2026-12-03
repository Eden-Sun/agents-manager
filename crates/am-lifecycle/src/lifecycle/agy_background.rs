use super::lc_host::LcHost;
use crate::composer_parse::{BoxState, box_state};
use crate::db;
use crate::herdr::{AgentStatus, HerdrClient, PaneRead};

pub const RELEASED_PREFIX: &str = "agy-background:";

pub async fn settle_stuck(app: &impl LcHost, run: &db::Run, hint: &str) -> anyhow::Result<bool> {
    if !is_due(app, run) || !screen_ready(&run.id, hint) {
        return Ok(false);
    }
    let lock = app.bot_lock(&run.bot_id).await;
    let _guard = lock.lock().await;
    let Some(fresh) = db::active_run(app.db(), &run.bot_id)
        .await?
        .filter(|r| r.id == run.id && r.state == "running" && r.agent_status == "idle")
    else {
        return Ok(false);
    };
    let Some(turn) = db::in_flight_turn(app.db(), &fresh.id)
        .await?
        .filter(|t| t.delivery == "ok")
    else {
        return Ok(false);
    };
    let Some(bot) = db::bot(app.db(), &fresh.bot_id).await? else {
        return Ok(false);
    };
    if super::grok_transcript::is_transcript_run(&bot, &fresh) {
        return Ok(false);
    }
    let sent = super::poller::turn_echo_texts(app, &turn.id).await?;
    let host = db::bot_host(app.db(), &fresh.bot_id).await?;
    let Some((session, transcript)) = super::agy_session::load(app, &fresh, &host).await? else {
        return Ok(false);
    };
    let Some(last) = crate::agy_support::parse_turns(&transcript)
        .pop()
        .filter(|last| {
            last.closed
                && sent
                    .iter()
                    .any(|prompt| prompt_matches(prompt, &last.prompt))
        })
    else {
        return Ok(false);
    };
    let evidence = crate::agy_support::stop_provenance(&transcript);
    let Some(reply) = evidence
        .foreground_reply
        .as_deref()
        .filter(|_| evidence.user_step == Some(last.step_index))
    else {
        return Ok(false);
    };
    let Some((client, screen)) = ready_screen(app, &fresh).await? else {
        return Ok(false);
    };
    if !is_due(app, &fresh) || !herdr_ready(&client, &fresh, &screen).await? {
        return Ok(false);
    }

    let native_turn = format!("{RELEASED_PREFIX}{}", last.step_index);
    let existing = format!("agy-stop:{}", last.step_index);
    let mut tx = db::begin_write(app.db()).await?;
    let stamped = sqlx::query(
        "UPDATE turns SET native_session_id=?, native_turn_id=?, delivery_verified=1
         WHERE id=? AND status='in_flight' AND delivery='ok'
         AND EXISTS (SELECT 1 FROM runs WHERE id=turns.run_id AND state='running' AND agent_status='idle' AND native_session_id=?)
         AND NOT EXISTS (SELECT 1 FROM turns WHERE native_session_id=? AND native_turn_id IN (?,?))",
    )
    .bind(&session)
    .bind(&native_turn)
    .bind(&turn.id)
    .bind(&session)
    .bind(&session)
    .bind(&native_turn)
    .bind(&existing)
    .execute(&mut *tx)
    .await?;
    if stamped.rows_affected() == 0 {
        return Ok(false);
    }
    let completed = super::turn_controller::set_status_on(
        &mut tx,
        &turn.id,
        "in_flight",
        "completed",
        "agy background work exceeded the wait limit",
    )
    .await?;
    if completed != super::turn_controller::Outcome::Applied {
        return Ok(false);
    }
    let message = super::messages::insert_message_tx(
        &mut tx,
        &turn.conversation_id,
        Some(&turn.id),
        "assistant",
        reply,
        "transcript",
        false,
        None,
    )
    .await?;
    super::screen::remember_pane_cursor_tx(&mut tx, &fresh.id, &screen).await?;
    tx.commit().await?;
    super::agy_busy::clear(&fresh.id);
    tracing::info!(turn = %turn.id, run = %fresh.id, "completed agy foreground turn from transcript after the background wait limit");
    super::messages::emit_message_added(app, &fresh.bot_id, message).await;
    super::messages::emit_turn(app, &turn.id).await;
    Ok(true)
}

pub async fn latest_release(
    pool: &sqlx::SqlitePool,
    run: &db::Run,
) -> anyhow::Result<Option<db::Turn>> {
    Ok(sqlx::query_as(
        "SELECT * FROM turns WHERE run_id=? AND native_session_id=? AND native_turn_id GLOB 'agy-background:*'
         ORDER BY completed_at DESC, rowid DESC LIMIT 1",
    )
    .bind(&run.id)
    .bind(&run.native_session_id)
    .fetch_optional(pool)
    .await?)
}

pub(super) async fn can_send_after_release(
    app: &impl super::s6_ports::QueueContext,
    run: &db::Run,
) -> anyhow::Result<bool> {
    if !is_due(app, run) || latest_release(app.db(), run).await?.is_none() {
        return Ok(false);
    }
    let Some((client, screen)) = ready_screen(app, run).await? else {
        return Ok(false);
    };
    herdr_ready(&client, run, &screen).await
}

fn is_due(app: &impl crate::background_jobs::JobCounts, run: &db::Run) -> bool {
    run.agent_status == "idle"
        && crate::background_jobs::duration(app, &run.id).is_some_and(|(_, _, stuck)| stuck)
}

async fn ready_screen(
    app: &impl crate::capabilities::HerdrRoutes,
    run: &db::Run,
) -> anyhow::Result<Option<(HerdrClient, PaneRead)>> {
    let Some(pane) = run.pane_id.as_deref() else {
        return Ok(None);
    };
    let Some(client) = app.herdr_for_run(run).await else {
        return Ok(None);
    };
    let screen = client.pane_read(pane, "visible", 60).await?;
    Ok(screen_ready(&run.id, &screen.text).then_some((client, screen)))
}

async fn herdr_ready(
    client: &HerdrClient,
    run: &db::Run,
    screen: &PaneRead,
) -> anyhow::Result<bool> {
    let Some(agent) = client.agent_get(&screen.pane_id).await? else {
        return Ok(false);
    };
    Ok(agent.agent_status.normalized() == AgentStatus::Idle
        && agent.interactive_ready
        && !agent.launch_pending
        && run
            .terminal_id
            .as_ref()
            .is_none_or(|terminal| agent.terminal_id.as_ref() == Some(terminal)))
}

pub fn prompt_matches(a: &str, b: &str) -> bool {
    !a.trim().is_empty() && a.trim().replace("\r\n", "\n") == b.trim().replace("\r\n", "\n")
}

fn screen_ready(run_id: &str, screen: &str) -> bool {
    crate::background_jobs::parse("agy", screen) > 0
        && super::agy_busy::live_state(run_id)
            .is_none_or(|state| !state.tool_confirmation_pending && state.pending_input_count == 0)
        && !crate::agy_screen::foreground_busy(screen)
        && crate::agy_screen::blocking_dialog(screen).is_none()
        && !crate::agy_screen::shortcuts_help_open(screen)
        && !crate::agy_screen::feedback_survey_open(screen)
        && !crate::tui_prompts::awaits_menu_choice(screen)
        && crate::tui_prompts::cold_resume_choice(screen).is_none()
        && box_state("agy", screen) == BoxState::Empty
}
